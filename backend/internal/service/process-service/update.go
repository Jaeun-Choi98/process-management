package processes

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

// 프로그램 업데이트: 서버의 폴더(또는 파일)를 브라우저 PC 에서 고른 폴더(또는 파일)로 바꾼다.
//
//  1. 화면이 고른 내용을 tar 로 묶어 올린다. 이름은 서버 쪽 대상 이름으로 맞춘다. (app → app/...)
//  2. Go 서버는 tar 를 한 항목씩 확인(대상 이름 아래의 폴더 · 일반 파일만)해 다시 묶으며 SSH 로 흘려보내고,
//     서버는 대상과 같은 폴더의 임시 폴더(.app.update.XXXXXX)에 푼다.
//  3. 끝까지 받은 것을 확인한 뒤에만 대상을 'app.bak.20261124-153012' 로 바꾸고 새 내용을 'app' 으로 옮긴다.
//     옮기지 못하면 원래 이름으로 되돌린다. 중간에 실패하면 임시 폴더만 지우고 대상은 건드리지 않는다.
//
// 서버 쪽은 SSH 계정의 홈 폴더 아래만 둘러보고 바꿀 수 있다. (심볼릭 링크를 따라간 실제 경로 기준)
const (
	UpdateDir  = "dir"
	UpdateFile = "file"
	// 큰 프로그램 폴더도 올릴 수 있게 길게 둔다.
	updateTimeout = 30 * time.Minute

	// 업데이트할 때 기존 프로그램을 옮겨 두는 폴더 (대상과 같은 폴더 안). 지금 버전은 그 안의 .<이름>.version 에 적는다.
	//   ~/app (지금 2.01.1), ~/versions/app@2.01.0, ~/versions/app@2.00.3, ~/versions/.app.version
	VersionsDir = "versions"
	// 받은 파일의 권한. 실행 권한은 같은 경로의 기존 파일을 따른다. (서버의 umask 가 적용된다)
	updateFileMode = 0o644
	updateDirMode  = 0o755
)

// RemoteDir 은 서버의 폴더 하나의 목록이다.
type RemoteDir struct {
	// SSH 계정의 홈 폴더 (실제 경로). 이 위로는 올라갈 수 없다.
	Home string `json:"home"`
	// 지금 폴더 (실제 경로)
	Path string `json:"path"`
	// 폴더 먼저, 이름 순. 심볼릭 링크는 가리키는 대상의 종류로 보인다.
	Entries []FileEntry `json:"entries"`
}

// UpdateResult 는 업데이트 결과다.
type UpdateResult struct {
	// 바뀐 대상 (실제 경로)
	Path string `json:"path"`
	// 새로 올린 버전
	Version string `json:"version"`
	// 이전 프로그램을 옮겨 둔 경로 (versions/<이름>@<이전 버전>)
	Backup string `json:"backup"`
	// 받은 파일 수 · 크기
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// 서버에서 실행하는 스크립트는 고정이고, 값은 'set --' 의 인자($1, $2 ...)로만 넘긴다.
const (
	// $1: 열 폴더 (비어 있으면 홈)
	browseScript = `fail() { echo "$1" >&2; exit 1; }
home=$(cd ~ && pwd -P) || fail '홈 폴더를 찾지 못했습니다'
d=$(cd -- "${1:-$home}" 2>/dev/null && pwd -P) || fail '폴더를 열 수 없습니다 (없거나 권한이 없습니다)'
case "$d/" in "$home"/*) ;; *) fail '홈 폴더 밖은 열 수 없습니다' ;; esac
printf '%s\n%s\n' "$home" "$d"
LC_ALL=C ls -lnAL -- "$d" 2>/dev/null
exit 0`

	// $1: 대상 경로, $2: dir · file. 표준 입력의 tar 를 대상 옆 임시 폴더에 풀고 그 경로를 출력한다.
	updatePrepareScript = `t=$1 kind=$2
fail() { echo "$1" >&2; exit 1; }
home=$(cd ~ && pwd -P) || fail '홈 폴더를 찾지 못했습니다'
n=${t##*/}
p=$(cd -- "${t%/*}/" 2>/dev/null && pwd -P) || fail '대상이 있는 폴더를 열 수 없습니다'
case "$p/" in "$home"/*) ;; *) fail '홈 폴더 밖은 바꿀 수 없습니다' ;; esac
dst=$p/$n
[ -L "$dst" ] && fail '심볼릭 링크는 바꿀 수 없습니다'
if [ "$kind" = dir ]; then
  [ -d "$dst" ] || fail '서버 쪽 대상이 폴더가 아닙니다'
else
  [ -f "$dst" ] || fail '서버 쪽 대상이 파일이 아닙니다'
fi
[ -w "$p" ] || fail "$p 에 쓰기 권한이 없습니다"
tmp=$(mktemp -d "$p/.$n.update.XXXXXX") || fail '임시 폴더를 만들지 못했습니다'
trap 'rm -rf -- "$tmp"' EXIT
tar --no-same-owner -xzf - -C "$tmp" || fail '받은 내용을 풀지 못했습니다'
new=$tmp/$n
[ "$(ls -A -- "$tmp")" = "$n" ] || fail '받은 내용이 올바르지 않습니다'
if [ "$kind" = dir ]; then
  [ -d "$new" ] || fail '받은 내용이 폴더가 아닙니다'
  # 기존에 실행 권한이 있던 파일은 새 파일에도 실행 권한을 준다.
  (cd -- "$new" && find . -type f -exec sh -c 'for f; do [ -x "$0/$f" ] && chmod +x "$f"; done; exit 0' "$dst" {} +) || fail '실행 권한을 맞추지 못했습니다'
else
  [ -f "$new" ] || fail '받은 내용이 파일이 아닙니다'
  if [ -x "$dst" ]; then chmod +x "$new" || fail '실행 권한을 맞추지 못했습니다'; fi
fi
trap - EXIT
printf '%s\n' "$tmp"`

	// 지금 프로그램($dst)을 옮겨 둘 이름($bak)을 정한다. ($vdir, $mark, $n, $ts 가 있어야 한다)
	// 지금 버전(기록이 없거나 이상하면 prev-<시각>)으로 versions/<이름>@<버전>, 이미 있으면 뒤에 시각(과 번호)을 붙인다.
	versionBackupName = `old=$(head -n 1 -- "$mark" 2>/dev/null)
case $old in ''|[!0-9A-Za-z]*|*[!0-9A-Za-z._+-]*) old=prev-$ts ;; esac
bak=$vdir/$n@$old
if [ -e "$bak" ] || [ -L "$bak" ]; then bak=$vdir/$n@$old-$ts; fi
i=1
while [ -e "$bak" ] || [ -L "$bak" ]; do bak=$vdir/$n@$old-$ts-$i; i=$((i+1)); done
`

	// $1: 대상 경로(실제 경로), $2: 임시 폴더, $3: 새 버전, $4: 시각 (이전 버전을 모를 때 · 이름이 겹칠 때)
	// 기존 프로그램은 versions/<이름>@<이전 버전> 으로 옮기고, 새 버전을 versions/.<이름>.version 에 적는다.
	updateSwapScript = `dst=$1 tmp=$2 ver=$3 ts=$4
n=${dst##*/}
new=$tmp/$n
vdir=${dst%/*}/` + VersionsDir + `
mark=$vdir/.$n.version
fail() { rm -rf -- "$tmp"; echo "$1" >&2; exit 1; }
if [ ! -d "$vdir" ]; then mkdir -- "$vdir" || fail "버전 폴더($vdir)를 만들지 못했습니다"; fi
` + versionBackupName + `mv -- "$dst" "$bak" || fail '기존 프로그램을 버전 폴더로 옮기지 못했습니다'
if ! mv -- "$new" "$dst"; then
  mv -- "$bak" "$dst"
  fail '새 내용을 옮기지 못해 기존 프로그램을 되돌렸습니다'
fi
rmdir -- "$tmp"
printf '%s\n' "$ver" > "$mark" || echo '버전 기록을 남기지 못했습니다' >&2
printf '%s\n' "$bak"`

	// $1: 대상 경로. 대상이 있는 폴더(실제 경로), 지금 버전, 버전 폴더 목록을 출력한다.
	listVersionsScript = `t=$1
fail() { echo "$1" >&2; exit 1; }
home=$(cd ~ && pwd -P) || fail '홈 폴더를 찾지 못했습니다'
p=$(cd -- "${t%/*}/" 2>/dev/null && pwd -P) || fail '대상이 있는 폴더를 열 수 없습니다'
case "$p/" in "$home"/*) ;; *) fail '홈 폴더 밖은 볼 수 없습니다' ;; esac
printf '%s\n' "$p"
head -n 1 -- "$p/` + VersionsDir + `/.${t##*/}.version" 2>/dev/null || echo
[ -d "$p/` + VersionsDir + `" ] && LC_ALL=C ls -lnAL -- "$p/` + VersionsDir + `" 2>/dev/null
exit 0`

	// $1: 대상 경로, $2: 바꿀 버전 (versions/<이름>@<버전>), $3: 시각
	// 지금 프로그램을 versions 로 옮기고(업데이트와 같은 이름 규칙) 고른 버전을 대상 자리로 옮긴다.
	switchVersionScript = `t=$1 ver=$2 ts=$3
fail() { echo "$1" >&2; exit 1; }
home=$(cd ~ && pwd -P) || fail '홈 폴더를 찾지 못했습니다'
n=${t##*/}
p=$(cd -- "${t%/*}/" 2>/dev/null && pwd -P) || fail '대상이 있는 폴더를 열 수 없습니다'
case "$p/" in "$home"/*) ;; *) fail '홈 폴더 밖은 바꿀 수 없습니다' ;; esac
dst=$p/$n vdir=$p/` + VersionsDir + `
mark=$vdir/.$n.version
src=$vdir/$n@$ver
[ -e "$src" ] && [ ! -L "$src" ] || fail "버전 폴더에 $n@$ver 이(가) 없습니다"
[ -L "$dst" ] && fail '심볼릭 링크는 바꿀 수 없습니다'
[ -e "$dst" ] || fail '서버 쪽 대상이 없습니다'
if [ -d "$dst" ]; then [ -d "$src" ] || fail '대상은 폴더인데 고른 버전은 파일입니다'
else [ -f "$src" ] || fail '대상은 파일인데 고른 버전은 폴더입니다'; fi
[ -w "$p" ] && [ -w "$vdir" ] || fail "$p 또는 $vdir 에 쓰기 권한이 없습니다"
` + versionBackupName + `mv -- "$dst" "$bak" || fail '지금 프로그램을 버전 폴더로 옮기지 못했습니다'
if ! mv -- "$src" "$dst"; then
  mv -- "$bak" "$dst"
  fail '고른 버전을 옮기지 못해 지금 프로그램을 되돌렸습니다'
fi
printf '%s\n' "$ver" > "$mark" || echo '버전 기록을 남기지 못했습니다' >&2
printf '%s\n' "$bak"`

	// $1: 대상 경로. 대상 옆에 남은 임시 폴더를 지운다. (같은 대상의 업데이트는 동시에 하나뿐이다)
	updateCleanupScript = `t=$1
p=$(cd -- "${t%/*}/" 2>/dev/null && pwd -P) || exit 0
rm -rf -- "$p/.${t##*/}.update."*`
)

// BrowseRemote 는 서버의 폴더 목록을 돌려준다. dir 이 비어 있으면 SSH 계정의 홈 폴더를 연다.
func (m *Monitor) BrowseRemote(ctx context.Context, serverID, dir string) (*RemoteDir, error) {
	server, err := m.findServer(serverID)
	if err != nil {
		return nil, err
	}
	if dir != "" {
		if err := checkRemotePath(dir); err != nil {
			return nil, err
		}
	}

	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	output, err := m.remote.run(ctx, server, scriptWithArgs(browseScript, dir))
	if err != nil {
		return nil, err
	}
	lines := strings.SplitN(output, "\n", 3)
	if len(lines) < 3 {
		return nil, fmt.Errorf("폴더 목록을 읽지 못했습니다: %q", output)
	}
	result := &RemoteDir{Home: lines[0], Path: lines[1], Entries: []FileEntry{}}
	for _, entry := range parseLS(lines[2]) {
		entry.Path = path.Join(result.Path, entry.Path)
		result.Entries = append(result.Entries, entry)
	}
	sort.SliceStable(result.Entries, func(i, j int) bool {
		a, b := result.Entries[i], result.Entries[j]
		if (a.Type == "dir") != (b.Type == "dir") {
			return a.Type == "dir"
		}
		return a.Path < b.Path
	})
	return result, nil
}

// UpdateRemote 는 서버의 target(kind: dir · file)을 src 의 내용으로 바꾼다.
// src 의 항목은 모두 target 의 이름(폴더면 그 아래)이어야 한다.
func (m *Monitor) UpdateRemote(ctx context.Context, serverID, target, kind, version string, src Source) (*UpdateResult, error) {
	server, err := m.findServer(serverID)
	if err != nil {
		return nil, err
	}
	if !versionPattern.MatchString(version) {
		return nil, &UserError{http.StatusBadRequest, "버전을 적어 주세요. 영문 · 숫자로 시작하고 영문 · 숫자 · . _ + - 로 40자까지 (예: 2.01.1, 2.1.0-rc1)"}
	}
	if kind != UpdateDir && kind != UpdateFile {
		return nil, &UserError{http.StatusBadRequest, fmt.Sprintf("알 수 없는 종류입니다: %s", kind)}
	}
	if err := checkRemotePath(target); err != nil {
		return nil, err
	}
	if target == "/" {
		return nil, &UserError{http.StatusBadRequest, "바꿀 대상을 골라야 합니다"}
	}
	if path.Base(target) == VersionsDir {
		return nil, &UserError{http.StatusBadRequest, "버전 폴더(" + VersionsDir + ")는 업데이트할 수 없습니다"}
	}

	// 같은 대상을 동시에 바꾸지 않는다.
	release, err := m.lockTarget(serverID, target, "이 대상을 업데이트하는 중입니다")
	if err != nil {
		return nil, err
	}
	defer release()

	tmp, result, err := m.sendPacked(ctx, server, scriptWithArgs(updatePrepareScript, target, kind), target, kind, "업데이트", src)
	if err != nil {
		return nil, err
	}
	// 브라우저가 끊어도 바꾸기는 끝까지 한다.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandTimeout)
	defer cancel()
	result.Path = path.Join(path.Dir(tmp), path.Base(target))
	output, err := m.remote.run(finishCtx, server, scriptWithArgs(updateSwapScript, result.Path, tmp, version, time.Now().Format("20060102-150405")))
	if err != nil {
		return nil, fmt.Errorf("업데이트하지 못했습니다: %w", err)
	}
	result.Version = version
	result.Backup = strings.TrimSuffix(output, "\n")
	return result, nil
}

// VersionEntry 는 버전 폴더에 있는 대상의 이전 버전 하나다.
type VersionEntry struct {
	// 버전 (versions/<이름>@<버전> 의 <버전>)
	Version string `json:"version"`
	// 절대 경로
	Path string `json:"path"`
	// dir · file
	Type     string `json:"type"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

// VersionList 는 대상의 지금 버전과 버전 폴더에 있는 이전 버전들이다. (높은 버전부터, prev-<시각> 은 뒤에)
type VersionList struct {
	Current  string         `json:"current"`
	Versions []VersionEntry `json:"versions"`
}

// ListVersions 는 target 옆 versions 폴더에 있는 target 의 버전들을 돌려준다.
func (m *Monitor) ListVersions(ctx context.Context, serverID, target string) (*VersionList, error) {
	server, err := m.findServer(serverID)
	if err != nil {
		return nil, err
	}
	if err := checkRemotePath(target); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	output, err := m.remote.run(ctx, server, scriptWithArgs(listVersionsScript, target))
	if err != nil {
		return nil, err
	}
	lines := strings.SplitN(output, "\n", 3)
	if len(lines) < 2 {
		return nil, fmt.Errorf("버전 목록을 읽지 못했습니다: %q", output)
	}
	list := &VersionList{Versions: []VersionEntry{}}
	if current := strings.TrimSpace(lines[1]); versionPattern.MatchString(current) {
		list.Current = current
	}
	if len(lines) < 3 {
		return list, nil
	}
	prefix := path.Base(target) + "@"
	for _, entry := range parseLS(lines[2]) {
		version, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok || !versionPattern.MatchString(version) || (entry.Type != "dir" && entry.Type != "file") {
			continue
		}
		list.Versions = append(list.Versions, VersionEntry{
			Version: version, Path: path.Join(lines[0], VersionsDir, entry.Path), Type: entry.Type, Size: entry.Size, Modified: entry.Modified,
		})
	}
	// mv 는 수정 시각을 그대로 두므로 시각으로는 순서를 알 수 없다. 버전으로 정렬한다.
	sort.SliceStable(list.Versions, func(i, j int) bool { return versionLess(list.Versions[j].Version, list.Versions[i].Version) })
	return list, nil
}

// versionLess 는 a 가 b 보다 낮은 버전인지다. 숫자는 숫자로 비교하고(2.9 < 2.10), 숫자로 시작하지 않는 것(prev-<시각>)은 가장 낮다.
func versionLess(a, b string) bool {
	numeric := func(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }
	if numeric(a) != numeric(b) {
		return !numeric(a)
	}
	for a != "" && b != "" {
		ca, cb := versionChunk(a), versionChunk(b)
		a, b = a[len(ca):], b[len(cb):]
		if ca == cb {
			continue
		}
		da, db := numeric(ca), numeric(cb)
		if da && db {
			na, nb := strings.TrimLeft(ca, "0"), strings.TrimLeft(cb, "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			continue
		}
		return ca < cb
	}
	return len(a) < len(b)
}

// versionChunk 는 s 앞의 숫자 묶음 또는 숫자가 아닌 묶음이다.
func versionChunk(s string) string {
	digit := s[0] >= '0' && s[0] <= '9'
	i := 1
	for i < len(s) && (s[i] >= '0' && s[i] <= '9') == digit {
		i++
	}
	return s[:i]
}

// SwitchVersion 은 target 을 versions 폴더의 version 으로 바꾼다. 지금 프로그램은 업데이트와 같이 versions 로 옮긴다.
func (m *Monitor) SwitchVersion(ctx context.Context, serverID, target, version string) (*UpdateResult, error) {
	server, err := m.findServer(serverID)
	if err != nil {
		return nil, err
	}
	if !versionPattern.MatchString(version) {
		return nil, &UserError{http.StatusBadRequest, fmt.Sprintf("버전이 올바르지 않습니다: %s", version)}
	}
	if err := checkRemotePath(target); err != nil {
		return nil, err
	}
	if target == "/" || path.Base(target) == VersionsDir {
		return nil, &UserError{http.StatusBadRequest, "바꿀 대상을 골라야 합니다"}
	}
	release, err := m.lockTarget(serverID, target, "이 대상을 업데이트하는 중입니다")
	if err != nil {
		return nil, err
	}
	defer release()

	// 브라우저가 끊어도 바꾸기는 끝까지 한다.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandTimeout)
	defer cancel()
	output, err := m.remote.run(ctx, server, scriptWithArgs(switchVersionScript, target, version, time.Now().Format("20060102-150405")))
	if err != nil {
		return nil, fmt.Errorf("버전을 바꾸지 못했습니다: %w", err)
	}
	backup := strings.TrimSuffix(output, "\n")
	return &UpdateResult{Path: path.Join(path.Dir(path.Dir(backup)), path.Base(target)), Version: version, Backup: backup}, nil
}

// versionPattern 은 업데이트할 때 적는 버전이다. 버전 폴더의 이름(<이름>@<버전>)에 그대로 쓴다.
var versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,39}$`)

// lockTarget 은 같은 서버 · 경로의 업데이트 · 설치가 동시에 돌지 않게 한다. 이미 진행 중이면 409 다.
func (m *Monitor) lockTarget(serverID, target, busyMessage string) (func(), error) {
	key := "update:" + serverID + ":" + target
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy[key] {
		return nil, &UserError{http.StatusConflict, busyMessage}
	}
	m.busy[key] = true
	return func() {
		m.mu.Lock()
		delete(m.busy, key)
		m.mu.Unlock()
	}, nil
}

func (m *Monitor) findServer(serverID string) (Server, error) {
	config, err := m.store.Load()
	if err != nil {
		return Server{}, err
	}
	for _, s := range config.Servers {
		if s.ID == serverID {
			return s, nil
		}
	}
	return Server{}, &UserError{http.StatusNotFound, fmt.Sprintf("'%s' 서버가 없습니다", serverID)}
}

// checkRemotePath 는 화면이 보낸 서버 경로를 확인한다. 작은따옴표로 감싸 명령에 넣으므로
// 작은따옴표와 제어 문자는 거부한다. (홈 폴더 밖인지는 서버에서 실제 경로로 확인한다)
func checkRemotePath(p string) error {
	invalid := &UserError{http.StatusBadRequest, fmt.Sprintf("경로가 올바르지 않습니다: %s", p)}
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return invalid
	}
	for _, r := range p {
		if r == '\'' || r < 0x20 || r == 0x7f {
			return invalid
		}
	}
	return nil
}

// scriptWithArgs 는 고정 스크립트 앞에 값을 위치 인자로 넣는다. 값은 checkRemotePath 등으로 작은따옴표가 없음을 확인한 것이다.
func scriptWithArgs(script string, args ...string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = "'" + arg + "'"
	}
	return "set -- " + strings.Join(quoted, " ") + "\n" + script
}
