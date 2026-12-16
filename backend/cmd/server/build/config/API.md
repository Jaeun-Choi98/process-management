# API 명세

화면(브라우저)은 사이트 서버(Go 서버)의 API 만 호출합니다. Go 서버가 각 서버에 SSH 로 접속해 정해진 명령만 실행합니다.

```
브라우저 ──HTTP──▶ Go 서버 (/api) ──SSH (비밀번호)──▶ 각 서버: ps / ls / tail / cat (INI) / kill / 시작 스크립트
                    └ 자동 재시작 감시 (watchIntervalMs 마다)
```

- 배포: **Go 서버**(`backend`, 기본 포트 `8088`)가 화면과 API 를 함께 제공합니다.
- 개발: `npm start`(`:3000`)가 `/api` 요청을 Go 서버로 전달합니다 (`frontend/src/setupProxy.js`, 주소는 `API_PROXY_TARGET`).
- 상태를 바꾸는 요청(`PUT`, `POST`)은 `Content-Type: application/json` 이 필요합니다. 아니면 `415` 입니다. (다른 사이트를 통한 요청 차단)
- 오류 응답은 모두 `{"error": "..."}` 형식입니다.
- `/api/health`, `/api/login`, 로그 전체 내려받기를 뺀 모든 API 는 로그인 토큰이 필요합니다: `Authorization: Bearer <토큰>`. 없거나 만료되면 `401` 이고, 화면은 로그인 화면으로 돌아갑니다.
  화면은 토큰을 탭마다 `sessionStorage` 에 두므로 새 탭 · 새 브라우저 창에서는 다시 로그인합니다.

---

## 1. 서버에서 실행하는 명령

설정에는 명령을 적지 않습니다. Go 서버가 아래 명령만 만들어 실행합니다.

| 용도 | 명령 |
|---|---|
| 상태 확인 | `LC_ALL=C ps -eo pid=,pcpu=,pmem=,etime=,args=` (서버마다 2초에 최대 1번, 여러 사람이 봐도 공유) |
| 로그 · INI 파일 목록 | `LC_ALL=C ls -lndt -- <패턴 ...>` (패턴은 셸이 펼침, 최대 1000개) |
| 로그 | `tail -n <줄 수> -- '<파일>'` |
| 로그 전체 내려받기 | `wc -c` 로 크기를 잰 뒤 `head -c <크기> -- '<파일>'` (출력을 그대로 흘려보냄, 최대 30분) |
| INI 읽기 | `wc -c` 로 1MB 이하인지 본 뒤 `cat -- '<파일>'` |
| INI 쓰기 | 받은 내용을 `<파일>.pm-new` 에 쓰고 크기가 맞는지 확인 → `cp -p` 로 `<파일>.bak` 백업 → `cat <파일>.pm-new > <파일>` (권한 · 소유자 유지) → 임시 파일 삭제 |
| 중지 | `kill -TERM <PID ...>` (PID 는 ps 결과에서 실행 판단 조건으로 찾은 값. 조건이 없으면 중지 · 재시작하지 않음) |
| 시작 | 아래 명령 (스크립트가 있는 폴더에서 계정의 로그인 셸 환경으로 백그라운드 실행, 출력 앞부분 64KB 는 `~/.process-management/start-<프로세스 id>.log`) → 조건이 있으면 5초 안에 조건에 맞는 프로세스가 보이는지 ps 로 확인. 안 보이면 `tail -n 20` 으로 그 파일 끝을 읽어 오류로 돌려줌 |
| 프로그램 업데이트 · 폴더 목록 | 홈 폴더 아래인지 확인(`cd ~ && pwd -P` 기준, 심볼릭 링크를 따라간 실제 경로) 뒤 `LC_ALL=C ls -lnAL -- '<폴더>'` |
| 프로그램 업데이트 · 바꾸기 | 대상 옆 임시 폴더(`.<이름>.update.XXXXXX`)에 `tar --no-same-owner -xzf -` 로 푼 뒤 (Go 서버가 gzip 으로 압축해 보냄), 끝까지 받은 것을 확인하고 `mv <대상> <대상 폴더>/versions/<이름>@<이전 버전>` → `mv <임시>/<이름> <대상>` (실패하면 되돌림) → 새 버전을 `versions/.<이름>.version` 에 기록 |

```
trap '' HUP
cd '<스크립트 폴더>' || exit 1
[ -f '<시작 스크립트>' ] && [ -x '<시작 스크립트>' ] || { echo '시작 스크립트가 없거나 실행 권한이 없습니다: ...' >&2; exit 1; }
d="$HOME/.process-management"
[ -d "$d" ] || mkdir -p -- "$d" || exit 1
"${SHELL:-/bin/sh}" -lic "[ -n \"\$BASH_VERSION\" ] && [ -f ~/.bashrc ] && . ~/.bashrc; cd '<스크립트 폴더>' && exec '<시작 스크립트>'" < /dev/null 2>&1 | PM_LOG="$d/start-<id>.log" sh -c 'head -c 65536 > "$PM_LOG"; exec cat > /dev/null' > /dev/null 2>&1 &
```

- 로그인 · 대화형 셸(`-li`)로 실행하므로 `.bash_profile` · `.profile` · `.bashrc` 의 환경 변수(`JAVA_HOME`, `PATH` 등)가 적용됩니다. 터미널에 로그인해 실행한 것과 같은 환경입니다.
  bash 로그인 셸은 `.bashrc` 를 직접 읽지 않아 한 번 더 읽습니다(`.bash_profile` 이 읽었으면 두 번). 터미널 없이 대화형으로 실행하므로 출력 파일에 `no job control in this shell` 한 줄이 남습니다.
- 출력은 앞부분 64KB 만 파일에 남기고 나머지는 버리므로, 계속 표준 출력에 쓰는 프로그램이어도 파일이 커지지 않습니다. 출력을 받는 쪽의 명령줄에는 경로 · 이름이 없어 실행 판단 조건에 걸리지 않습니다.

- SSH 연결은 서버마다 열어 두고 재사용합니다. 설정을 저장하면 모두 닫고 다시 연결합니다.
- 응답 없는 서버(갑자기 꺼짐 · 네트워크 끊김)에 끝없이 기다리지 않도록 단계마다 시간을 정하고, 넘으면 **연결을 끊습니다**: TCP 연결 15초, SSH 협상 · 로그인 20초, 열어 둔 연결에서 세션 열기 10초, 명령 30초(+ 닫기 5초). 열어 둔 연결에는 15초마다 keepalive 를 보내 15초 안에 답이 없으면 버립니다. (터미널 연결도 같음)
- 상태 조회(`/api/status`)는 서버 응답을 최대 10초 기다리고, 넘은 서버만 `error` 로 돌려줍니다. 그 서버의 확인은 뒤에서 계속합니다. 자동 재시작 감시도 서버마다 따로 돌아, 응답 없는 서버가 다른 서버의 확인을 막지 않습니다.
- 처음 접속한 서버의 호스트 키를 `known_hosts` 에 기록하고, 다음부터 키가 다르면 접속하지 않습니다.
- SSH 접속은 15초, 명령은 30초 안에 끝나지 않으면 실패로 처리합니다.

### 자동 재시작

`autoRestart` 를 켠 프로세스는 Go 서버가 `watchIntervalMs`(기본 10초)마다 확인합니다. (ps 결과는 화면 조회와 공유)
`autoRestart` 와 실행 판단 조건은 모니터링 화면의 **조건** 창에서 바꿉니다. (`PUT /api/processes/:id/watch`)

- **실행 판단 조건**: 상태 표시 · 중지 · 자동 재시작이 모두 같은 조건을 씁니다.
  - 이름 · 문자열 방식: ps 명령줄 첫 단어의 파일 이름이 `matchName` 과 같고, 명령줄에 `matchArgs` 가 들어 있는 프로세스. 비워 둔 쪽은 보지 않습니다.
  - 정규식 방식: 명령줄 전체가 `matchRegex` 에 맞는 프로세스.
- 조건에 맞는 프로세스가 없으면 시작 스크립트를 실행합니다(위 시작 명령). 그 뒤 `restartDelayMs`(기본 30초) 동안은 뜨기를 기다리고, 그래도 없으면 다시 실행합니다.
- 시작했는데 5초 안에 조건에 맞는 프로세스가 보이지 않는 일이 **연달아 3번** 생기면 자동 재시작을 멈춥니다(`paused` · `gaveUp`). 같은 프로그램이 조건에 안 맞아 계속 중복 실행되는 것도 막습니다. 원인을 고친 뒤 화면에서 시작 · 재시작하면 다시 켜집니다.
- 화면에서 **stop** 하면 **start** · **restart** 할 때까지 자동 재시작을 멈춥니다. 화면에서 시작해도 `restartDelayMs` 동안은 자동으로 다시 실행하지 않습니다.
- 두 값은 설정 파일에서 매번 읽으므로, 저장하면 다음 확인부터 바로 적용됩니다.
- 멈춤 상태 · 재시작 횟수는 Go 서버 메모리에만 있어서, Go 서버를 다시 켜면 초기화됩니다.
- 자동 시작은 Go 서버 로그에 `[WATCHDOG]` 으로 남습니다.

---

## 2. 사이트 API

### POST /api/login

`{"user": "admin", "password": "..."}` → `{"token": "<64자>", "name": "관리자", "admin": true}`.
관리자 계정은 Go 서버 `internal/config/config.go` 의 `AuthUser` · `AuthPasswordSHA256`(비밀번호의 sha256, 16진수) 상수이고, 그 밖의 아이디는 사용자 파일(`[AUTH] USERS_FILE`)에서 찾습니다. (`admin` 은 `false`)
토큰은 Go 서버 메모리에만 있어 Go 서버를 다시 시작하면 모두 만료되고, `SESSION_MIN`(기본 60분) 동안 쓰지 않아도 만료됩니다.

| 상태 코드 | 의미 |
|---|---|
| `400` | 아이디 또는 비밀번호가 비어 있음 |
| `401` | 아이디 또는 비밀번호가 맞지 않음 |
| `429` | 같은 IP 에서 5번 연달아 틀려 1분 동안 막힘 |

### POST /api/logout

이 토큰을 만료시킵니다. `204`.

### GET /api/me

이 토큰으로 로그인한 사용자 `{"name": "김운영", "admin": false}`. 화면은 새로고침 뒤 관리자인지 다시 알 때 씁니다.

### 사용자 관리 (관리자만)

관리자 토큰이 아니면 `403`. 사용자 파일에는 아이디를 HMAC-SHA256, 비밀번호를 bcrypt 로 저장하므로 응답에도 아이디 · 비밀번호는 없습니다.
아이디는 영문 · 숫자 · `. _ @ -` 3~32자(대소문자 구분, `admin` 불가), 이름은 1~30자, 비밀번호는 8자 이상 72바이트 이하입니다.

| 요청 | 본문 | 응답 |
|---|---|---|
| `GET /api/users` | | `[{"key", "name", "createdAt", "updatedAt"}]` |
| `POST /api/users` | `{"id", "name", "password"}` | 추가한 사용자 |
| `PUT /api/users/:key` | `{"name", "id"?, "password"?}` (비우면 그대로) | 바꾼 사용자. 아이디 · 비밀번호를 바꾸면 그 사용자의 토큰이 모두 만료 |
| `DELETE /api/users/:key` | | `204`. 그 사용자의 토큰이 모두 만료 |

`400` 형식이 틀림 · `404` 없는 사용자 · `409` 아이디 · 이름이 겹침.

### POST /api/download-ticket

`{"ticket": "..."}`. 로그 전체 내려받기처럼 헤더를 실을 수 없는 링크에 붙이는 1회용 표입니다. 30초 안에 한 번만 쓸 수 있습니다.

### GET /api/config

그룹 · 서버 · 프로세스 설정을 조회합니다. 비밀번호 대신 저장 여부(`hasPassword`)만 내려줍니다.

```json
{
  "version": "a59dbb97...",
  "pollIntervalMs": 5000,
  "watchIntervalMs": 10000,
  "restartDelayMs": 30000,
  "groups": [{ "slug": "uw", "name": "의왕" }],
  "servers": [
    { "id": "uw-app1", "group": "uw", "label": "의왕 APP 1", "host": "10.0.0.11", "port": 22, "user": "ops", "hasPassword": true }
  ],
  "processes": [
    { "id": "shelter", "server": "uw-app1", "label": "Shelter", "matchName": "java", "matchArgs": "/opt/shelter/shelter.jar",
      "startScript": "/opt/shelter/start.sh", "logFiles": ["logs/*.log", "/var/log/shelter/*.log"],
      "autoRestart": true }
  ]
}
```

| 필드 | 필수 | 설명 |
|---|---|---|
| version | | **조회 · 저장 전용**. 설정 파일 내용의 sha256. 파일에는 쓰지 않습니다. 저장(PUT) 때 그대로 돌려보냅니다 |
| pollIntervalMs | | 상태 확인 주기(ms). 1000 이상. 없으면 5000 |
| watchIntervalMs | | 자동 재시작 확인 주기(ms). 1000 이상. 없으면 10000 |
| restartDelayMs | | 시작한 뒤 프로세스가 뜨기를 기다리는 시간(ms). 이 시간 안에는 다시 자동 시작하지 않음. 1000 이상. 없으면 30000 |
| groups[].slug | O | 주소 경로. 영문 소문자 · 숫자 · `-`. `all` `api` `config` `static` `log-config` 제외 |
| groups[].name | O | 탭 · 제목에 보일 이름 |
| servers[].id | O | 고유 id |
| servers[].group | O | 그룹 slug |
| servers[].label | | 표시 이름 (없으면 id) |
| servers[].host | O | 호스트 이름 또는 IP |
| servers[].port | | SSH 포트 (없으면 22) |
| servers[].user | O | SSH 사용자 |
| servers[].password | | **쓰기 전용**. 저장할 때 비워 두면 기존 비밀번호를 유지합니다. 단 host · port · user 가 바뀌었으면 다시 넣어야 합니다 |
| servers[].hasPassword | | **조회 전용**. 비밀번호가 저장되어 있으면 true |
| servers[].baseDir | | 기본 폴더 (절대 경로). 시작 스크립트의 상대 경로 기준. 비우면 `/home/<user>` (root 는 `/root`) |
| processes[].id | O | 고유 id (모든 서버에서 유일) |
| processes[].server | O | 서버 id |
| processes[].label | | 표시 이름 (없으면 id) |
| processes[].matchName | | 실행 판단 조건: 실행 파일 이름 (경로 · 공백 없이, 정확히 일치) |
| processes[].matchArgs | | 실행 판단 조건: 명령줄에 들어 있어야 하는 문자열 (정규식 아님) |
| processes[].matchRegex | | 실행 판단 조건: 명령줄(args) 전체에 대한 정규식 (Go RE2 문법). matchName · matchArgs 와 함께 쓸 수 없음. 셋 다 없으면 상태를 확인하지 않음 |
| processes[].logFiles | | 로그 파일 패턴 목록 (선택, 최대 10개). **비우면 시작 스크립트 폴더의 한 단계 위 폴더의 `*.log` … `*/*/*/*/*/*.log` (6단계). 위 폴더가 너무 얕으면 시작 스크립트 폴더의 5단계**. 상대 경로는 시작 스크립트 폴더 기준(`..` 금지), 절대 경로는 그대로. 영문 · 숫자 · `. _ - /` 와 `* ?`. `* ?` 는 `/` 를 넘지 않고 `**` 는 금지, 펼친 경로의 앞 두 폴더는 와일드카드 없이 |
| processes[].iniFiles | | INI 파일 패턴 목록 (선택). 비우면 시작 스크립트 폴더 아래 3단계까지의 `*.ini`. 규칙은 logFiles 와 같고 `.ini` 로 끝나야 합니다 |
| processes[].startScript | | 시작 스크립트 (영문 · 숫자 · `. _ - /`). `/` 로 시작하지 않으면 서버 `baseDir` 기준 상대 경로 (`..` 불가) |
| processes[].autoRestart | | `true` 면 자동 재시작. `startScript` 와 실행 판단 조건 필요 |

예전 형식(`match` · `watchName` · `watchArgs`)의 설정 파일은 읽을 때 조건 하나로 바뀝니다. 감시 조건이 있으면 `matchName` · `matchArgs` 로, 없으면 `match` 를 `matchRegex` 로 씁니다. 저장(PUT)할 때는 새 필드만 받습니다.

### PUT /api/config

`설정` 에서 **저장**을 누르면 호출합니다. 설정 전체를 교체하고, 저장된 설정을 GET 과 같은 형식(새 `version`)으로 돌려줍니다.

- 본문의 `version` 은 설정 창을 열 때 GET 으로 받은 값입니다. 지금 파일의 version 과 다르면(그 사이 **조건** 창, 다른 사용자, 파일 직접 수정으로 바뀌었으면) 덮어쓰지 않고 `409` 입니다. 화면은 설정 창을 열 때마다 최신 설정을 다시 읽습니다.
- 스크립트로 저장할 때도 먼저 GET 으로 받은 `version` 을 넣어야 합니다. (설정 파일이 아직 없으면 빈 값)

| 상태 코드 | 의미 |
|---|---|
| `400` | 형식 오류. 문제를 모두 모아 `{"error": "...\nservers[1].host: ..."}` 로 돌려줌. 알 수 없는 필드도 거부 |
| `409` | 설정 창을 연 뒤 다른 곳에서 설정이 바뀜 |
| `413` | 본문이 1MB 를 넘음 |
| `500` | 파일을 저장하지 못함 |

> 설정 파일(`env.ini` 의 `[PROCESSES] FILE`, 기본 `./data/processes.json`)에는 비밀번호가 평문으로 들어 있으므로 `0600` 으로 저장합니다.

### GET /api/status?group=uw

그룹의 서버별 프로세스 상태를 서버마다 동시에 확인합니다. `group=all`(기본값)이면 전체입니다. 화면은 `pollIntervalMs` 마다 지금 보고 있는 그룹만 호출합니다.

```json
{
  "servers": [
    {
      "id": "uw-app1",
      "checkedAt": "2026-11-19T11:15:19+09:00",
      "processes": [
        { "id": "shelter", "instances": [{ "pid": 4321, "cpu": 12.5, "mem": 3.2, "elapsed": "2-01:02:03", "command": "java -jar /opt/shelter/shelter.jar" }],
          "watch": { "restarts": 1, "lastRestartAt": "2026-11-19T10:02:03+09:00" } }
      ]
    },
    { "id": "uw-db", "error": "ssh ops@10.0.0.12:22 접속 실패: ... connection refused", "checkedAt": "...", "processes": [] }
  ]
}
```

- `instances` 는 실행 판단 조건에 맞는 프로세스입니다. 비어 있으면 중지된 프로세스입니다. (조건이 없는 프로세스도 비어 있습니다)
- `watch` 는 `autoRestart` 를 켠 프로세스에만 있습니다. `paused` 자동 재시작이 멈췄는지(`gaveUp` 이 `true` 면 시작해도 계속 뜨지 않아 멈춤, 아니면 화면에서 중지), `restarts` Go 서버가 켜진 뒤 자동으로 시작한 횟수, `lastRestartAt` 마지막 자동 시작 시각, `lastError` 마지막 자동 시작 · 확인 오류.
- SSH 접속에 실패한 서버는 `error` 에 이유가 들어가고, 나머지 서버의 결과는 그대로 옵니다. (응답은 `200`)
- 없는 그룹이면 `404`

### GET /api/processes/:id/files?root=log

`root`(`log` 로그 파일, 기본값 · `ini` INI 파일)의 패턴에 맞는 파일 목록입니다. 최근 수정 순이며, 폴더는 보여주지 않습니다.
`patterns` 는 실제로 쓴 절대 경로 패턴입니다. (비워 두었으면 시작 스크립트 폴더 기준 기본 패턴, 상대 경로는 펼친 결과)

```json
{
  "patterns": ["/opt/shelter/logs/*.log", "/opt/shelter/logs/*/*.log"],
  "entries": [
    { "path": "/opt/shelter/logs/app.log", "type": "file", "size": 1234, "modified": "Nov 19 11:15" },
    { "path": "/opt/shelter/logs/current.log", "type": "link", "size": 7, "modified": "Nov 18  2025", "target": "app.log" },
    { "path": "/opt/shelter/logs/2026-11/app.log", "type": "file", "size": 4096, "modified": "Nov 18  2025" }
  ],
  "truncated": false
}
```

- `type`: `file` · `link`(심볼릭 링크). `modified` 는 `ls` 가 보여주는 시각 그대로입니다.
- 1000개를 넘으면 최근 것만 주고 `truncated: true` 입니다.
- 맞는 파일이 없는 패턴은 무시합니다. (권한이 없어 못 읽는 폴더도 오류 없이 빠집니다)

| 상태 코드 | 의미 |
|---|---|
| `400` | 쓸 패턴이 없음(시작 스크립트도 패턴도 없음, 시작 스크립트 폴더가 너무 얕음), 알 수 없는 `root` |
| `404` | 없는 프로세스 |
| `502` | SSH 실패 |
| `504` | 30초 안에 다 찾지 못함 (찾는 폴더 아래가 너무 넓음). `"<.log|.ini> 로 끝나는 파일을 찾을 수 없습니다.\n..."` 로 설정에서 [찾아보기]로 폴더 · 파일을 고르라고 안내 |

### GET /api/processes/:id/log?path=/opt/shelter/logs/app.log&lines=200

로그 파일 패턴에 맞는 `path`(절대 경로) 파일의 마지막 `lines` 줄(1~2000, 기본 200)을 돌려줍니다. 응답 `200` `{"output": "...\n"}`

| 상태 코드 | 의미 |
|---|---|
| `400` | 패턴이 등록되지 않음, `path` 없음, 패턴에 맞지 않거나 `..` · 작은따옴표 · 제어 문자가 들어간 경로 |
| `404` | 없는 프로세스 |
| `502` | SSH 실패 또는 tail 실패 (파일 없음 · 권한 없음 등, 서버의 오류 문구 포함) |

### GET /api/processes/:id/log/download?path=/opt/shelter/logs/app.log&ticket=...

로그 파일 패턴에 맞는 파일 전체를 첨부 파일로 내려받습니다. (`Content-Disposition: attachment`)

- 링크로 받으므로 토큰 대신 `POST /api/download-ticket` 으로 받은 1회용 표(`ticket`)가 필요합니다. 없거나 이미 썼거나 30초가 지났으면 `401` 입니다.

- 시작할 때 잰 크기만큼만 보내고 `Content-Length` 로 알려줍니다. (받는 동안 로그가 늘어나도 길이가 맞도록)
- Go 서버는 파일을 메모리에 모으지 않고 SSH 출력을 그대로 흘려보냅니다. 브라우저에서 취소하면 서버 쪽 명령도 멈춥니다.
- 화면의 **화면 내용**은 이 API 를 쓰지 않고, 화면에 보이는 줄로 브라우저에서 바로 파일을 만듭니다.
- 보내기 시작한 뒤 실패하면 상태 코드를 바꿀 수 없어 브라우저에는 내려받기 실패로 보입니다. (Go 서버 로그에 남습니다)

| 상태 코드 | 의미 |
|---|---|
| `400` | 패턴이 등록되지 않음, 패턴에 맞지 않는 경로 |
| `401` | 1회용 표가 없거나 만료됨 |
| `404` | 없는 프로세스 |
| `502` | SSH 실패, 파일 없음 · 권한 없음 |

### GET /api/processes/:id/ini?path=/opt/shelter/conf/app.ini

INI 파일 패턴에 맞는 `path`(절대 경로) 파일을 통째로 읽습니다. 응답 `200` `{"content": "...", "hash": "<sha256>"}`

| 상태 코드 | 의미 |
|---|---|
| `400` | 패턴이 등록되지 않음, 패턴에 맞지 않는 경로 |
| `404` | 없는 프로세스 |
| `422` | UTF-8 이 아닌 파일 (EUC-KR 등). 그대로 저장하면 글자가 깨지므로 열지 않습니다 |
| `502` | SSH 실패, 파일 없음 · 권한 없음, 1MB 초과 |

### PUT /api/processes/:id/ini?path=/opt/shelter/conf/app.ini

파일 내용을 바꿉니다. 본문 `{"content": "...", "baseHash": "<읽을 때 받은 hash>"}`, 응답은 GET 과 같은 형식(새 hash)입니다.

- 지금 파일의 hash 가 `baseHash` 와 다르면(연 뒤 다른 곳에서 바뀌었으면) 덮어쓰지 않고 `409` 입니다.
- 바꾸기 전 내용은 같은 폴더의 `<파일>.bak` 에 남깁니다. (매번 덮어씀, 한 단계만 보관)
- 줄바꿈은 받은 그대로 씁니다. 화면은 원래 CRLF 였던 파일을 CRLF 로 되돌려 보냅니다.
- 요청한 IP 와 크기를 서버 로그에 남깁니다.

| 상태 코드 | 의미 |
|---|---|
| `400` | 위 GET 과 같음, 본문 형식 오류 |
| `409` | 연 뒤 다른 곳에서 바뀜, 같은 파일을 저장하는 중 |
| `413` | 1MB 초과 |
| `502` | SSH 실패, 쓰기 권한 없음(폴더에도 쓰기 권한이 필요), 내용을 끝까지 받지 못함 |

### PUT /api/processes/:id/watch

모니터링 화면의 **조건** 창에서 프로세스 하나의 실행 판단 조건 · 자동 재시작만 바꿉니다. 본문 `{"autoRestart": true, "matchName": "java", "matchArgs": "-jar /opt/app/app.jar", "matchRegex": ""}`.
응답은 `GET /api/config` 와 같은 형식의 전체 설정입니다.

| 상태 코드 | 의미 |
|---|---|
| `400` | 자동 재시작인데 조건이 없음, 정규식과 이름 · 문자열을 함께 씀, 시작 스크립트가 없음 등 (`"autoRestart: ..."` 형식) |
| `404` | 없는 프로세스 |

### GET /api/processes/:id/watch-test?name=java&args=app.jar (또는 ?regex=...)

저장하기 전의 실행 판단 조건(`name` · `args` 중 하나 이상, 또는 `regex`)에 지금 서버의 ps 에서 맞는 프로세스를 돌려줍니다. 저장 전 확인용입니다. 응답 `200` `{"instances": [{ "pid": 4321, ... }]}`. 조건이 없거나 정규식이 잘못되었으면 `400`

### POST /api/processes/:id/start · stop · restart

프로세스를 시작 · 중지 · 재시작합니다. 본문은 `{}` 입니다. 응답 `200` `{"message": "중지했습니다 · 시작했습니다 (PID 4321)"}`

- **stop**: ps 로 찾은 PID 에 SIGTERM 을 보내고, 사라질 때까지 최대 10초 기다립니다. 이미 중지되어 있으면 `"이미 중지되어 있습니다"`. 자동 재시작을 멈춥니다.
- **start**: 시작 스크립트를 실행하고, 실행 판단 조건이 있으면 5초 안에 조건에 맞는 프로세스가 보이는지 확인합니다. 보이지 않으면 `502` 와 함께 스크립트 출력의 마지막 20줄을 돌려줍니다. 조건이 없으면 확인 없이 `"시작 명령을 보냈습니다"`. 이미 실행 중이면 `409`
- **restart**: stop 후 start. 중지되어 있었으면 start 만 합니다.
- start · restart 는 멈춘 자동 재시작을 다시 켭니다.
- 같은 프로세스에 작업이 진행 중이면 `409`. 요청한 IP 와 결과를 서버 로그에 남깁니다.

| 상태 코드 | 의미 |
|---|---|
| `400` | 시작 스크립트가 등록되지 않음 (start · restart) |
| `404` | 없는 프로세스 또는 동작 |
| `409` | 이미 실행 중 (start) · 다른 작업 진행 중 |
| `502` | SSH 실패, 명령 실패, 10초 안에 종료되지 않음 |

### GET /api/servers/:id/browse?path=/home/ops/app

프로그램 업데이트 창의 서버 쪽 폴더 목록입니다. `path` 가 없으면 SSH 계정의 홈 폴더를 엽니다. 홈 폴더 밖은 열 수 없습니다.

```json
{ "home": "/home/ops", "path": "/home/ops/app",
  "entries": [{ "path": "/home/ops/app/lib", "type": "dir", "size": 4096, "modified": "Nov 24 15:30" }] }
```

- 폴더 먼저, 이름 순. 심볼릭 링크는 가리키는 대상의 종류(`dir` · `file`)로 옵니다. 대상이 없는 링크는 `link`, 장치 파일 등은 `other`.

### POST /api/servers/:id/install?path=/home/ops/myapp&start=bin/start.sh&label=내 앱

새 폴더에 프로그램을 설치하고 프로세스로 등록합니다. 본문은 tar(`Content-Type: application/x-tar`, 항목은 모두 `myapp/` 아래)입니다.
응답 `200` `{"path": "/home/ops/myapp", "processId": "myapp", "files": 120, "bytes": 35000000}`

- `path` 는 홈 폴더 아래, 아직 없어야 합니다. 폴더 이름은 영문 · 숫자 · `. _ -`. 이미 있으면 `502` (업데이트를 쓰세요)
- `start` 는 설치 폴더 안의 시작 파일(상대 경로, 선택). 그 파일과 모든 `*.sh` 에 실행 권한을 줍니다.
- 프로세스 id 는 폴더 이름(소문자, 겹치면 `-2` …), 시작 스크립트는 서버 기본 폴더 아래면 상대 경로로 등록합니다. 실행 판단 조건은 비워 둡니다.
  화면은 시작한 뒤 새로 뜬 프로세스로 `PUT /api/processes/:id/watch` 를 보내 조건을 정합니다.
- 받는 방식 · 중간에 끊겼을 때의 처리는 업데이트와 같습니다. 올리기 전에 이름 · 경로 · 등록 가능 여부를 먼저 확인합니다(`400`).

### POST /api/uploads?name=myapp-1.2.tar.gz

압축 파일(`.zip` `.tar.gz` `.tgz` `.tar`)을 Go 서버에 받아 두고 목록을 돌려줍니다. 본문은 압축 파일 그대로, `Content-Type: application/octet-stream`.
쓰지 않으면 1시간 뒤 지웁니다. 최대 크기는 `env.ini` `[UPLOAD] MAX_MB` (넘으면 `413`).

```json
{ "id": "3f2a...", "name": "myapp-1.2.tar.gz", "format": "tar.gz", "root": "myapp-1.2", "files": 120, "bytes": 35000000,
  "entries": [{ "path": "bin/start.sh", "type": "file", "size": 120, "exec": true }, { "path": "lib/a.so", "type": "link", "target": "a.so.1" }] }
```

- `root`: 맨 위가 폴더 하나뿐이면 그 이름. `entries` 는 그것을 벗긴 경로입니다. 폴더 항목은 따로 없을 수 있습니다.
- 폴더 · 파일 · 압축 파일 안을 가리키는 링크만 받습니다. (`..` · 절대 경로 · 밖을 가리키는 링크 · 하드 링크 · 장치 파일은 `400`)
- macOS 가 넣는 `__MACOSX/` · `._*` · `.DS_Store` 는 뺍니다. 푼 크기가 받은 크기의 50배를 넘으면 `400`.

### DELETE /api/uploads/:id

받아 둔 압축 파일을 지웁니다. (창을 닫을 때) 응답 `204`.

### POST /api/servers/:id/install-upload

받아 둔 압축 파일로 설치합니다. 본문 `{"upload": "<id>", "path": "/home/ops/myapp", "start": "bin/start.sh", "label": "앱", "sub": "app"}`. 응답 · 규칙은 `install` 과 같습니다.
`sub` 는 `update-upload` 와 같이 압축 파일 안의 기준 폴더입니다. `start` 는 그 기준 폴더 안의 경로입니다.
설치하면 받아 둔 파일을 지웁니다. 실패하면 남겨 두어 다시 시도할 수 있습니다.

### POST /api/servers/:id/update-upload

받아 둔 압축 파일로 서버의 폴더를 바꿉니다. 본문 `{"upload": "<id>", "path": "/home/ops/myapp", "sub": "app", "version": "2.01.1"}`. 응답 · 규칙은 `update`(`kind=dir`)와 같습니다.
`sub` 를 주면 압축 파일 안의 그 폴더(맨 위 폴더를 벗긴 경로)를 기준으로 그 아래만 올립니다. 없는 폴더면 `400`.

### GET /api/servers/:id/ps

서버에서 지금 실행 중인 프로세스입니다. `조건` 창의 '실행 중인 프로세스에서 고르기' 에 씁니다. (`ps` 결과를 상태 확인과 공유)
PID 1 · 커널 스레드(`[kworker/0:1]` 등) · 상태 확인용 `ps` 는 뺍니다. 응답 `{"processes": [{"pid": 1234, "cpu": 0.5, "mem": 1.2, "elapsed": "01:02:03", "command": "java -jar /opt/app/app.jar"}]}`

### GET /api/servers/:id/versions?path=/home/ops/app

지금 버전(`<대상 폴더>/versions/.<이름>.version`, 없으면 `""`)과 `versions/<이름>@<버전>` 목록(높은 버전부터, 숫자는 숫자로 비교, `prev-<시각>` 은 맨 뒤)입니다.
응답 `{"current": "2.01.1", "versions": [{"version": "2.01.0", "path": "/home/ops/versions/app@2.01.0", "type": "dir", "size": 4096, "modified": "Dec 7 14:17"}]}`.
화면은 '새 버전' 창에 지금 버전을 미리 채우고, '다른 버전으로' 창에 목록을 보여줍니다.

### POST /api/servers/:id/switch-version

`{"path": "/home/ops/app", "version": "2.01.0"}` → 응답은 `update` 와 같은 형식(`files` · `bytes` 는 0). 대상을 `versions/<이름>@<버전>` 으로 바꿉니다.
지금 것은 업데이트와 같은 규칙으로 `versions/<이름>@<지금 버전>` 으로 옮기고, 고른 버전을 `.<이름>.version` 에 적습니다. 폴더는 폴더로, 파일은 파일로만 바꿉니다.
없는 버전 · 종류가 다르면 `502`(서버 메시지), 버전 형식이 틀리면 `400`, 같은 대상을 바꾸는 중이면 `409`. 프로세스는 재시작하지 않습니다. (화면이 고른 프로세스를 재시작)

### POST /api/servers/:id/update?path=/home/ops/app&kind=dir&version=2.01.1

서버의 폴더(`kind=dir`) 또는 파일(`kind=file`)을 본문의 tar 내용으로 바꿉니다. `Content-Type: application/x-tar` 가 필요합니다.
응답 `200` `{"path": "/home/ops/app", "version": "2.01.1", "backup": "/home/ops/versions/app@2.01.0", "files": 120, "bytes": 35000000}`

- tar 의 항목은 모두 대상 이름(파일이면 `app.jar`, 폴더면 `app/` 아래)이어야 하고, 폴더 · 일반 파일만 받습니다. Go 서버가 한 항목씩 확인해 다시 묶어 보냅니다.
- `version` 은 필수입니다. 영문 · 숫자로 시작하고 영문 · 숫자 · `. _ + -` 로 40자까지 (예: `2.01.1`, `2.1.0-rc1`).
- 기존 대상은 같은 폴더의 `versions/` (없으면 만듦) 안 `<이름>@<이전 버전>` 으로 옮깁니다. 이전 버전은 `versions/.<이름>.version` 에 적힌 값이고, 없으면 `prev-<YYYYMMDD-HHmmss>` 입니다.
  같은 이름이 이미 있으면(같은 버전을 다시 올림) 뒤에 `-<YYYYMMDD-HHmmss>` (와 `-1`, `-2` …)를 붙입니다. 바꾼 뒤 새 버전을 `.<이름>.version` 에 적습니다.
  끝까지 받지 못하거나 확인에 실패하면 대상은 그대로 두고 임시 폴더만 지웁니다. 버전 폴더는 지우지 않으므로 필요 없는 버전은 직접 지웁니다.
- 받은 파일 권한은 644(폴더 755, 서버의 umask 적용)이고, 같은 경로의 기존 파일에 실행 권한이 있었으면 새 파일에도 줍니다. 소유자는 SSH 계정입니다.
- 이 API 는 프로세스를 재시작하지 않습니다. 화면은 업데이트가 성공하면 고른 프로세스마다 `POST /api/processes/:id/restart` 를 차례로 보냅니다. 최대 30분 걸릴 수 있습니다. 요청한 IP 와 결과를 서버 로그에 남깁니다.

| 상태 코드 | 의미 |
|---|---|
| `400` | 경로 · 종류 · 버전이 올바르지 않음, 대상이 `versions` 폴더, tar 항목이 대상 이름 밖이거나 폴더 · 파일이 아님 |
| `404` | 없는 서버 |
| `409` | 같은 대상을 업데이트하는 중 |
| `415` | `Content-Type: application/x-tar` 가 아님 |
| `502` | SSH 실패, 홈 폴더 밖, 서버 쪽 종류가 다름(폴더 ↔ 파일), 권한 없음, 중간에 끊김 |

### POST /api/servers/:id/terminal

`{"cols": 80, "rows": 24}` (글자 수) → `{"id": "<터미널 id>"}`. 서버에 새 SSH 연결을 열고 pty(`xterm-256color`) 로그인 셸을 시작합니다.
공용 SSH 연결과 따로 열기 때문에 설정을 저장해도 끊기지 않습니다. 30초 안에 출력 받기(`output`)를 시작하지 않으면 닫습니다.

| 상태 코드 | 의미 |
|---|---|
| `400` | 크기가 없거나 범위 밖 (1 ~ 1000 × 1 ~ 500) |
| `404` | 없는 서버 |
| `429` | 이미 20개가 열려 있음 |
| `502` | SSH 접속 · pty · 셸 시작 실패 |

### GET /api/terminals/:tid/output

터미널 출력(바이트 그대로, `application/octet-stream`)을 셸이 끝날 때까지 이어서 보냅니다. **이 요청이 끝나면(창 · 탭을 닫음) 셸과 SSH 연결도 닫습니다.**
한 터미널에 한 번만 붙을 수 있고(`409`), 없거나 닫혔으면 `404` 입니다. 로그인 헤더가 필요해서 화면은 `EventSource` 대신 `fetch` 의 스트림 응답으로 읽습니다.

### POST /api/terminals/:tid/input

키 입력 · 붙여 넣기(UTF-8 바이트, `Content-Type: application/octet-stream`, 최대 64KB) → `204`. 화면은 순서가 바뀌지 않도록 한 번에 하나씩 보내고, 그동안 들어온 입력은 모아서 보냅니다.
닫힌 터미널이면 `404` 또는 `410`.

### POST /api/terminals/:tid/resize

`{"cols": 120, "rows": 40}` → `204`. 화면 크기가 바뀌면 서버에 알려 `vim` · `top` 이 다시 그리게 합니다.

### DELETE /api/terminals/:tid

터미널을 닫습니다. 이미 닫혔어도 `204`.

### GET /api/health

서버 동작 확인용입니다. 응답 `200` `{"status": "ok"}`

### GET /log-config

Go 서버의 로그 레벨을 조회(`GET /log-config`)하거나 바꿉니다(`GET /log-config?level=debug`, `debug` / `info` / `warn` / `error`). 재시작하면 `env.ini` 값으로 돌아갑니다.

### 화면 · 정적 파일

| 경로 | 내용 |
|---|---|
| `/` | `/all` 로 이동 |
| `/all`, `/<그룹 slug>` 등 확장자 없는 경로 | 화면(`index.html`). 그룹 주소에서는 상단 탭 · 설정이 그 그룹만 다룹니다 |
| `/config/README.md` | 화면 위 소개 · 사용 방법 |
| `/config/API.md` | 이 문서 |

없는 파일(확장자가 있는 경로), `.ini` · `.map` 파일, `/api` 아래의 없는 경로는 `404` 입니다.

> 로그인이 없으므로 화면에 접속할 수 있는 사람은 누구나 설정을 바꾸고 프로세스를 중지할 수 있습니다. 내부망에서만 열어 두세요.
