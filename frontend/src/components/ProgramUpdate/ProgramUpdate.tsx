import React, { useCallback, useEffect, useRef, useState } from 'react';
import Icon from '../Icon/Icon';
import { ProcessEntry, RemoteDir, RemoteEntry, ServerEntry, UpdateResult, VersionList } from '../../types/config';
import { requestApi, uploadApi } from '../../api/client';
import { ARCHIVE_ACCEPT, archiveBaseName, deleteUpload, saveUpload } from '../../api/uploads';
import { buildTar } from '../../utils/tar';
import { buildLocalTree, describeLocal, Kind, LocalNode, tarEntries, treeFromUpload } from '../../utils/localFiles';
import { formatDateTime, formatSize } from '../../utils/format';
import { baseDirOf, hasCondition, scriptPath, VERSION_PATTERN } from '../../utils/schema';
import './ProgramUpdate.css';

interface ProgramUpdateProps {
  server: ServerEntry;
  /** 이 서버의 프로세스 (업데이트 후 재시작할 대상 고르기) */
  processes: ProcessEntry[];
  /** 재시작한 뒤 호출한다. (상태 새로고침) */
  onRestarted: () => void;
  onClose: () => void;
}

const SERVERS_API = `${process.env.PUBLIC_URL}/api/servers`;
const PROCESSES_API = `${process.env.PUBLIC_URL}/api/processes`;

/** 재시작할 수 없는 이유. 재시작은 실행 판단 조건으로 중지한 뒤 시작 스크립트를 실행한다. */
const restartProblem = (p: ProcessEntry) =>
  !p.startScript ? '시작 스크립트가 없습니다' : !hasCondition(p) ? '실행 판단 조건이 없습니다' : null;

/**
 * 업데이트 대상과 관련 있어 보이는 프로세스: 시작 스크립트가 바꾸는 폴더 안에 있거나(폴더),
 * 바꾸는 파일과 같은 폴더에 있는(파일) 프로세스. 경로는 글자로만 비교하므로 처음 체크 상태로만 쓴다.
 */
const isRelated = (p: ProcessEntry, baseDir: string, target: string, kind: Kind) => {
  const script = scriptPath(p.startScript, baseDir) ?? '';
  return kind === 'dir' ? script.startsWith(`${target}/`) : script.startsWith(`${target.slice(0, target.lastIndexOf('/'))}/`);
};

type RestartResult = { name: string; ok: boolean; text: string };

const KIND_TEXT: Record<Kind, string> = { dir: '폴더', file: '파일' };

const baseName = (path: string) => path.slice(path.lastIndexOf('/') + 1);
const parentPath = (path: string) => path.slice(0, path.lastIndexOf('/')) || '/';
const remoteKind = (entry: RemoteEntry): Kind | null => (entry.type === 'dir' || entry.type === 'file' ? entry.type : null);

/**
 * 프로그램 업데이트: 왼쪽은 서버(SSH 계정의 홈 아래), 오른쪽은 내 PC 에서 고른 폴더 · 파일.
 * 양쪽에서 하나씩 고르고 '프로그램 업데이트' 를 누르면 서버의 대상은 '<이름>.bak.<날짜-시각>' 으로 남고
 * 내 PC 의 내용이 같은 이름으로 올라간다. 폴더는 폴더로, 파일은 파일로만 바꿀 수 있다.
 */
const ProgramUpdate: React.FC<ProgramUpdateProps> = ({ server, processes, onRestarted, onClose }) => {
  const base = `${SERVERS_API}/${encodeURIComponent(server.id)}`;
  const serverLabel = server.label || server.id;

  const [remote, setRemote] = useState<RemoteDir | null>(null);
  const [remoteLoading, setRemoteLoading] = useState(false);
  const [remoteError, setRemoteError] = useState<string | null>(null);
  const [remoteSelected, setRemoteSelected] = useState<RemoteEntry | null>(null);

  /** 내 PC 쪽: 뿌리부터 지금 폴더까지 */
  const [localPath, setLocalPath] = useState<LocalNode[]>([]);
  const [localSelected, setLocalSelected] = useState<LocalNode | null>(null);
  /** 압축 파일 안에서 고른 기준 폴더 (맨 위 폴더를 벗긴 경로, 압축 파일 전체면 '') */
  const [archiveSub, setArchiveSub] = useState('');
  const folderInput = useRef<HTMLInputElement>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const archiveInput = useRef<HTMLInputElement>(null);

  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  /** 마지막으로 한 일의 결과 (업데이트 또는 다른 버전으로 바꾸기) */
  const [result, setResult] = useState<(UpdateResult & { switched: boolean }) | null>(null);
  /** 업데이트 후 재시작할 프로세스 id */
  const [restartIds, setRestartIds] = useState<Set<string>>(new Set());
  /** 업데이트 후 재시작 중인 프로세스 이름 (진행 표시) */
  const [restarting, setRestarting] = useState<string | null>(null);
  const [restartResults, setRestartResults] = useState<RestartResult[]>([]);
  /**
   * 업데이트 버튼을 누르면 여는 '새 버전' 창. current: 서버에 적힌 지금 버전 (undefined: 읽는 중, '': 기록 없음, null: 읽지 못함)
   */
  const [versionAsk, setVersionAsk] = useState<{ current: string | null | undefined; value: string } | null>(null);
  /** '다른 버전으로' 창. list: 읽는 중이면 null */
  const [versionPick, setVersionPick] = useState<{ list: VersionList | null; error: string | null; selected: string | null } | null>(null);
  /** 올린 바이트 수 / 전체. 다 올린 뒤에는 서버가 확인하고 바꾸는 동안 기다린다. */
  const [progress, setProgress] = useState<{ loaded: number; total: number; doneText: string } | null>(null);

  /** 폴더를 연다. 열면 그 폴더(실제 경로)를, 못 열면 null 을 돌려준다. */
  const loadRemote = useCallback(
    async (path: string): Promise<RemoteDir | null> => {
      setRemoteLoading(true);
      setRemoteError(null);
      try {
        const query = path ? `?${new URLSearchParams({ path })}` : '';
        const dir = await requestApi<RemoteDir>(`${base}/browse${query}`);
        setRemote(dir);
        setRemoteSelected(null);
        return dir;
      } catch (e) {
        setRemoteError(e instanceof Error ? e.message : String(e));
        return null;
      } finally {
        setRemoteLoading(false);
      }
    },
    [base]
  );

  /** 프로세스 버튼으로 연 폴더와 그 안의 시작 파일 이름 (목록에서 강조) */
  const [scriptHint, setScriptHint] = useState<{ dir: string; name: string; process: string } | null>(null);
  /** 프로세스의 시작 파일이 있는 폴더로 바로 간다. */
  const jumpToProcess = async (p: ProcessEntry) => {
    const script = scriptPath(p.startScript, baseDir);
    if (!script) return;
    const slash = script.lastIndexOf('/');
    const dir = await loadRemote(script.slice(0, slash) || '/');
    setScriptHint(dir ? { dir: dir.path, name: script.slice(slash + 1), process: p.label || p.id } : null);
  };
  /** 시작 파일이 있는 프로세스 (프로세스 버튼) */
  const jumpTargets = processes.filter(p => p.startScript);

  // 서버 기본 폴더(비워 두면 /home/<user>)에서 시작한다. 열 수 없으면(없음 · 홈 밖) 실제 홈 폴더.
  const baseDir = baseDirOf(server);
  useEffect(() => {
    const open = async () => {
      try {
        setRemote(await requestApi<RemoteDir>(`${base}/browse?${new URLSearchParams({ path: baseDir })}`));
      } catch {
        await loadRemote('');
      }
    };
    void open();
  }, [base, baseDir, loadRemote]);

  // React 의 input 속성에는 webkitdirectory 가 없어 직접 붙인다.
  useEffect(() => {
    folderInput.current?.setAttribute('webkitdirectory', '');
  }, []);

  /** 압축 파일을 열었으면 그 압축 파일 (Go 서버에 받아 둔 것) */
  const archive = localPath[0]?.children[0]?.upload;

  /** 닫을 때 받아 둔 압축 파일을 지운다. (업데이트에 쓴 것은 Go 서버가 이미 지웠다) */
  const close = () => {
    if (archive) void deleteUpload(archive.id);
    onClose();
  };
  const versionAskOpen = versionAsk !== null;
  const versionPickOpen = versionPick !== null;
  const closeRef = useRef(close);
  closeRef.current = close;

  useEffect(() => {
    // '새 버전' · '다른 버전으로' 창이 열려 있으면 그 창만 닫는다.
    const closeOnEscape = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || busy) return;
      if (versionAskOpen) setVersionAsk(null);
      else if (versionPickOpen) setVersionPick(null);
      else closeRef.current();
    };
    window.addEventListener('keydown', closeOnEscape);
    return () => window.removeEventListener('keydown', closeOnEscape);
  }, [busy, versionAskOpen, versionPickOpen]);

  /** 내 PC 쪽에 보여줄 것을 바꾼다. 고른 것이 하나뿐이므로 바로 선택해 둔다. 전에 받아 둔 압축 파일은 지운다. */
  const showLocal = (root: LocalNode) => {
    if (archive && archive.id !== root.children[0]?.upload?.id) void deleteUpload(archive.id);
    setLocalPath([root]);
    setLocalSelected(root.children[0] ?? null);
    setArchiveSub('');
    setResult(null);
  };

  const pickLocal = (e: React.ChangeEvent<HTMLInputElement>, folder: boolean) => {
    const files = Array.from(e.target.files ?? []);
    e.target.value = '';
    if (files.length === 0) return;
    const folderName = folder ? files[0].webkitRelativePath.split('/')[0] : undefined;
    showLocal(buildLocalTree(files, folderName));
  };

  /** 압축 파일은 바로 Go 서버에 올려 두고(목록 확인) 폴더처럼 보여준다. 업데이트할 때 그것을 쓴다. */
  const pickArchive = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    const doneText = '다 올렸습니다. 압축 파일 목록을 읽는 중...';
    setBusy(true);
    setError(null);
    setProgress({ loaded: 0, total: file.size, doneText });
    try {
      const upload = await saveUpload(file, (loaded, total) => setProgress({ loaded, total, doneText }));
      const node = treeFromUpload(upload, upload.root || archiveBaseName(file.name));
      showLocal({ ...node, name: '', upload: undefined, children: [node] });
    } catch (err) {
      setError(`압축 파일을 올리지 못했습니다: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setProgress(null);
      setBusy(false);
    }
  };

  // 서버 쪽 대상을 고르면 관련 있어 보이는 프로세스를 재시작 대상으로 미리 체크한다.
  const remoteSelectedPath = remoteSelected?.path;
  const remoteSelectedType = remoteSelected ? remoteKind(remoteSelected) : null;
  useEffect(() => {
    if (!remoteSelectedPath || !remoteSelectedType) return;
    setRestartIds(new Set(processes.filter(p => !restartProblem(p) && isRelated(p, baseDir, remoteSelectedPath, remoteSelectedType)).map(p => p.id)));
  }, [remoteSelectedPath, remoteSelectedType, processes, baseDir]);

  const toggleRestart = (id: string, checked: boolean) =>
    setRestartIds(prev => {
      const next = new Set(prev);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });

  /** 고른 프로세스를 하나씩 재시작한다. 실패해도 나머지는 계속한다. */
  const restartSelected = async (targets: ProcessEntry[]) => {
    const results: RestartResult[] = [];
    for (const p of targets) {
      const name = p.label || p.id;
      setRestarting(name);
      try {
        const response = await requestApi<{ message: string }>(`${PROCESSES_API}/${encodeURIComponent(p.id)}/restart`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: '{}',
        });
        results.push({ name, ok: true, text: response.message });
      } catch (e) {
        results.push({ name, ok: false, text: e instanceof Error ? e.message : String(e) });
      }
      setRestartResults([...results]);
    }
    setRestarting(null);
    onRestarted();
  };

  const localDir = localPath[localPath.length - 1];

  /**
   * 내 PC 쪽 항목을 고른다. 압축 파일은 통째로, 또는 그 안의 폴더를 기준으로만 쓴다. (파일은 고를 수 없다)
   * 안쪽 폴더를 고르면 그 폴더의 내용만 올린다. (예: app.zip 안이 app/app/start.sh 처럼 한 단계 더 감싸져 있을 때)
   */
  const selectLocal = (node: LocalNode) => {
    if (!archive) {
      setLocalSelected(node);
      return;
    }
    if (node.kind !== 'dir') return;
    // localPath: [가상 뿌리, 압축 파일, 그 안의 폴더 ...]
    setArchiveSub(node.upload ? '' : [...localPath.slice(2).map(n => n.name), node.name].join('/'));
    setLocalSelected(node);
  };
  /** 요약 · 확인 문구에 쓸 내 PC 쪽 이름 */
  const localLabel = localSelected ? (archive ? `${archive.name}${archiveSub ? ` 안의 ${archiveSub}/` : ''}` : localSelected.name) : '';
  const remoteSelectedKind = remoteSelected ? remoteKind(remoteSelected) : null;
  const mismatch = remoteSelectedKind !== null && localSelected !== null && remoteSelectedKind !== localSelected.kind;
  const ready = remoteSelectedKind !== null && localSelected !== null && !mismatch && !busy;

  /** 업데이트 버튼: 서버에 적힌 지금 버전을 읽어 '새 버전' 창을 연다. (지금 버전을 고쳐 쓰기 쉽게 미리 채운다) */
  const askVersion = async () => {
    if (!remoteSelected) return;
    setVersionAsk({ current: undefined, value: '' });
    try {
      const { current } = await requestApi<VersionList>(`${base}/versions?${new URLSearchParams({ path: remoteSelected.path })}`);
      setVersionAsk(ask => (ask && ask.current === undefined ? { current, value: ask.value || current } : ask));
    } catch {
      setVersionAsk(ask => (ask && ask.current === undefined ? { ...ask, current: null } : ask));
    }
  };

  const runUpdate = async (version: string) => {
    if (!remoteSelected || !localSelected || !remoteSelectedKind) return;
    const name = baseName(remoteSelected.path);
    const restartTargets = processes.filter(p => restartIds.has(p.id) && !restartProblem(p));
    setVersionAsk(null);

    setBusy(true);
    setError(null);
    setResult(null);
    setRestartResults([]);
    try {
      let updated: UpdateResult;
      if (archive) {
        // 압축 파일: 이미 Go 서버에 있으므로 풀어서 서버로 보내기만 한다. (폴더로만 바꿀 수 있다)
        setProgress({ loaded: 1, total: 1, doneText: '압축을 풀어 서버로 보내고 바꾸는 중...' });
        updated = await requestApi<UpdateResult>(`${base}/update-upload`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ upload: archive.id, path: remoteSelected.path, sub: archiveSub, version }),
        });
      } else {
        const body = buildTar(tarEntries(localSelected, name));
        const doneText = '다 올렸습니다. 서버에서 확인하고 바꾸는 중...';
        setProgress({ loaded: 0, total: body.size, doneText });
        const query = new URLSearchParams({ path: remoteSelected.path, kind: remoteSelectedKind, version });
        updated = await uploadApi<UpdateResult>(`${base}/update?${query}`, body, 'application/x-tar', (loaded, total) =>
          setProgress({ loaded, total, doneText })
        );
      }
      setResult({ ...updated, switched: false });
    } catch (e) {
      // 업데이트가 실패하면 재시작하지 않는다.
      setError(`업데이트하지 못했습니다: ${e instanceof Error ? e.message : String(e)}`);
      setBusy(false);
      setProgress(null);
      return;
    }
    setProgress(null);
    await afterChange(restartTargets);
  };

  /** 업데이트 · 바꾸기가 성공한 뒤: 고른 프로세스를 재시작하고 서버 목록을 다시 읽는다. */
  const afterChange = async (restartTargets: ProcessEntry[]) => {
    try {
      if (restartTargets.length > 0) await restartSelected(restartTargets);
      await loadRemote(remote?.path ?? '');
    } finally {
      setBusy(false);
    }
  };

  /** '다른 버전으로' 버튼: 고른 대상의 versions 폴더 목록을 읽어 창을 연다. */
  const pickVersion = async () => {
    if (!remoteSelected) return;
    setVersionPick({ list: null, error: null, selected: null });
    try {
      const list = await requestApi<VersionList>(`${base}/versions?${new URLSearchParams({ path: remoteSelected.path })}`);
      setVersionPick(pick => (pick ? { ...pick, list } : pick));
    } catch (e) {
      setVersionPick(pick => (pick ? { ...pick, error: e instanceof Error ? e.message : String(e) } : pick));
    }
  };

  /** 고른 대상을 versions 폴더의 version 으로 바꾼다. 지금 것은 versions 로 옮긴다. */
  const runSwitch = async (version: string) => {
    if (!remoteSelected) return;
    const restartTargets = processes.filter(p => restartIds.has(p.id) && !restartProblem(p));
    setVersionPick(null);
    setBusy(true);
    setError(null);
    setResult(null);
    setRestartResults([]);
    try {
      const switched = await requestApi<UpdateResult>(`${base}/switch-version`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: remoteSelected.path, version }),
      });
      setResult({ ...switched, switched: true });
    } catch (e) {
      setError(`버전을 바꾸지 못했습니다: ${e instanceof Error ? e.message : String(e)}`);
      setBusy(false);
      return;
    }
    await afterChange(restartTargets);
  };

  const uploaded = progress !== null && progress.loaded >= progress.total;
  const percent = progress && progress.total > 0 ? Math.floor((progress.loaded / progress.total) * 100) : 0;

  /** 목록의 한 줄: 누르면 선택, 두 번 누르거나 Enter 면 폴더를 연다. */
  const row = (key: string, kind: Kind | null, name: string, selected: boolean, onSelect: () => void, onOpen: (() => void) | null, meta: React.ReactNode) => (
    <li key={key}>
      <button
        className={`program-update-row${selected ? ' program-update-row-selected' : ''}`}
        onClick={onSelect}
        onDoubleClick={() => onOpen?.()}
        onKeyDown={e => {
          if (e.key === 'Enter' && onOpen) {
            e.preventDefault();
            onOpen();
          }
        }}
        disabled={busy}
        title={name}
      >
        <Icon name={kind === 'file' ? 'file' : 'folder'} className={kind ? undefined : 'program-update-muted'} />
        <span className="program-update-name">{name}</span>
        <span className="program-update-meta">{meta}</span>
      </button>
    </li>
  );

  const upRow = (key: string, onOpen: () => void) => (
    <li key={key}>
      <button className="program-update-row" onClick={onOpen} disabled={busy} title="상위 폴더">
        <Icon name="arrow-up" />
        <span className="program-update-name">..</span>
      </button>
    </li>
  );

  return (
    <div className="program-update-backdrop" onMouseDown={e => e.target === e.currentTarget && !busy && close()}>
      <div className="program-update" role="dialog" aria-modal="true" aria-label="프로그램 업데이트">
        <header className="program-update-header">
          <div>
            <strong>프로그램 업데이트</strong>
            <span>{serverLabel}</span>
            <span>
              {server.user}@{server.host}
            </span>
          </div>
          <button className="btn-icon" onClick={close} disabled={busy} title="닫기 (Esc)">
            <Icon name="close" />
          </button>
        </header>

        <div className="program-update-panes">
          {/* 왼쪽: 서버 */}
          <section className="program-update-pane" aria-label="서버">
            <div className="program-update-pane-title">
              <strong>서버</strong>
              <code title={remote?.path}>{remote?.path ?? '...'}</code>
              <button className="btn-icon" onClick={() => loadRemote(remote?.path ?? '')} disabled={remoteLoading || busy} title="새로고침">
                <Icon name="refresh" />
              </button>
            </div>
            {jumpTargets.length > 0 && (
              <div className="program-update-jump" aria-label="프로세스 폴더로 가기">
                <span>프로세스</span>
                {jumpTargets.map(p => (
                  <button
                    key={p.id}
                    className="btn-text"
                    onClick={() => jumpToProcess(p)}
                    disabled={busy || remoteLoading}
                    title={`${scriptPath(p.startScript, baseDir)} 이(가) 있는 폴더로 갑니다`}
                  >
                    {p.label || p.id}
                  </button>
                ))}
              </div>
            )}
            {remoteError && <div className="program-update-error">{remoteError}</div>}
            {remoteLoading && !remote ? (
              <div className="program-update-placeholder">불러오는 중...</div>
            ) : remote ? (
              <ul className="program-update-list">
                {remote.path !== remote.home && upRow('..', () => loadRemote(parentPath(remote.path)))}
                {remote.entries.length === 0 && <li className="program-update-placeholder">빈 폴더입니다.</li>}
                {remote.entries.map(entry => {
                  const kind = remoteKind(entry);
                  const isScript = scriptHint?.dir === remote.path && scriptHint.name === baseName(entry.path);
                  return row(
                    entry.path,
                    kind,
                    baseName(entry.path),
                    remoteSelected?.path === entry.path,
                    () => kind && setRemoteSelected(entry),
                    kind === 'dir' ? () => loadRemote(entry.path) : null,
                    (isScript ? `${scriptHint?.process} 시작 파일 · ` : '') +
                      (kind === 'file' ? `${formatSize(entry.size)} · ${entry.modified}` : kind === 'dir' ? entry.modified : '바꿀 수 없는 항목')
                  );
                })}
              </ul>
            ) : null}
            <small className="program-update-hint">
              위의 프로세스를 누르면 그 시작 파일이 있는 폴더로 갑니다. SSH 계정의 홈 폴더 아래만 볼 수 있습니다. 두 번 누르면 폴더를 엽니다.
            </small>
          </section>

          {/* 오른쪽: 내 PC */}
          <section className="program-update-pane" aria-label="내 PC">
            <div className="program-update-pane-title">
              <strong>내 PC</strong>
              <code title={localPath.slice(1).map(n => n.name).join('/')}>{localPath.length > 1 ? localPath.slice(1).map(n => n.name).join('/') : ''}</code>
              <button className="btn btn-secondary" onClick={() => folderInput.current?.click()} disabled={busy}>
                <Icon name="folder" />
                폴더 열기
              </button>
              <button className="btn btn-secondary" onClick={() => fileInput.current?.click()} disabled={busy}>
                <Icon name="file" />
                파일 열기
              </button>
              <button className="btn btn-secondary" onClick={() => archiveInput.current?.click()} disabled={busy} title="zip · tar.gz · tgz · tar 를 폴더처럼 올립니다">
                <Icon name="file" />
                압축 파일
              </button>
              <input ref={folderInput} type="file" hidden onChange={e => pickLocal(e, true)} />
              <input ref={archiveInput} type="file" accept={ARCHIVE_ACCEPT} hidden onChange={pickArchive} />
              <input ref={fileInput} type="file" hidden onChange={e => pickLocal(e, false)} />
            </div>
            {!localDir ? (
              <div className="program-update-placeholder">
                올릴 폴더나 파일을 여세요. 브라우저가 '업로드할까요?' 를 물으면 허용하세요. (프로그램 업데이트를 누르기 전에는 서버로 보내지 않습니다)
              </div>
            ) : (
              <ul className="program-update-list">
                {localPath.length > 1 && upRow('..', () => setLocalPath(path => path.slice(0, -1)))}
                {localDir.children.length === 0 && <li className="program-update-placeholder">빈 폴더입니다.</li>}
                {localDir.children.map(node =>
                  row(
                    node.name,
                    node.kind,
                    node.name,
                    localSelected === node,
                    () => selectLocal(node),
                    node.kind === 'dir' ? () => setLocalPath(path => [...path, node]) : null,
                    node.kind === 'file' && node.file
                      ? `${formatSize(node.bytes)} · ${formatDateTime(node.file.lastModified)}`
                      : `파일 ${node.files.toLocaleString()}개 · ${formatSize(node.bytes)}`
                  )
                )}
              </ul>
            )}
            <small className="program-update-hint">
              {archive
                ? '압축 파일 안의 폴더를 누르면 그 폴더를 기준으로 올립니다. (안이 app/app/... 처럼 한 번 더 감싸져 있을 때) 두 번 누르면 폴더를 엽니다.'
                : '빈 폴더는 올라가지 않습니다. 두 번 누르면 폴더를 엽니다.'}
            </small>
          </section>
        </div>

        <footer className="program-update-footer">
          <div className="program-update-summary">
            <div>
              <span>서버</span>
              {remoteSelected && remoteSelectedKind ? (
                <code>
                  {remoteSelected.path} ({KIND_TEXT[remoteSelectedKind]})
                </code>
              ) : (
                <em>바꿀 폴더 · 파일을 고르세요</em>
              )}
            </div>
            <div>
              <span>내 PC</span>
              {localSelected ? (
                <code>
                  {localLabel} ({KIND_TEXT[localSelected.kind]}, {describeLocal(localSelected)})
                </code>
              ) : (
                <em>올릴 폴더 · 파일을 고르세요</em>
              )}
            </div>
            {processes.length > 0 && (
              <fieldset className="program-update-restart" disabled={busy}>
                <legend>업데이트 후 재시작</legend>
                {processes.map(p => {
                  const problem = restartProblem(p);
                  return (
                    <label key={p.id} title={problem ?? scriptPath(p.startScript, baseDir)}>
                      <input type="checkbox" checked={!problem && restartIds.has(p.id)} disabled={problem !== null} onChange={e => toggleRestart(p.id, e.target.checked)} />
                      {p.label || p.id}
                      {problem && <em> ({problem})</em>}
                    </label>
                  );
                })}
              </fieldset>
            )}
            {mismatch && (
              <div className="program-update-warn">
                폴더는 폴더로, 파일은 파일로만 바꿀 수 있습니다. (서버: {KIND_TEXT[remoteSelectedKind!]}, 내 PC: {KIND_TEXT[localSelected!.kind]})
              </div>
            )}
            {progress && (
              <div className="program-update-progress">
                <progress value={progress.loaded} max={progress.total || 1} />
                <span>
                  {uploaded
                    ? progress.doneText
                    : `올리는 중 ${formatSize(progress.loaded)} / ${formatSize(progress.total)} (${percent}%)`}
                </span>
              </div>
            )}
            {error && <div className="program-update-error">{error}</div>}
            {result && (
              <div className="program-update-ok">
                {result.switched
                  ? `버전을 바꿨습니다: ${result.path} → 버전 ${result.version}. 이전 프로그램은 ${result.backup} 에 옮겨 두었습니다.`
                  : `업데이트했습니다: ${result.path} → 버전 ${result.version} (파일 ${result.files.toLocaleString()}개, ${formatSize(result.bytes)}). 이전 프로그램은 ${result.backup} 에 옮겨 두었습니다.`}
                {restartResults.length === 0 && !restarting && ' 재시작한 프로세스는 없습니다. (실행 중이면 다시 시작해야 반영됩니다)'}
              </div>
            )}
            {restarting && <div className="program-update-progress">재시작 중: {restarting}...</div>}
            {restartResults.map(r => (
              <div key={r.name} className={r.ok ? 'program-update-ok' : 'program-update-error'}>
                {r.name} 재시작: {r.text}
              </div>
            ))}
          </div>
          <div className="program-update-actions">
            <button className="btn btn-secondary" onClick={close} disabled={busy}>
              닫기
            </button>
            <button
              className="btn btn-secondary"
              onClick={pickVersion}
              disabled={remoteSelectedKind === null || busy}
              title="고른 서버 폴더 · 파일을 versions 폴더에 있는 이전 버전으로 바꿉니다"
            >
              다른 버전으로
            </button>
            <button className="btn btn-primary" onClick={askVersion} disabled={!ready}>
              <Icon name="upload" />
              {busy ? (restarting ? '재시작 중...' : uploaded ? '바꾸는 중...' : `올리는 중 ${percent}%`) : '프로그램 업데이트'}
            </button>
          </div>
        </footer>

        {versionPick && remoteSelected && remoteSelectedKind && (() => {
          const name = baseName(remoteSelected.path);
          const kindText = KIND_TEXT[remoteSelectedKind];
          const { list, error: pickError, selected } = versionPick;
          const restartTargets = processes.filter(p => restartIds.has(p.id) && !restartProblem(p));
          return (
            <div className="program-update-ask-backdrop" onMouseDown={e => e.target === e.currentTarget && setVersionPick(null)}>
              <form
                className="program-update-ask"
                role="dialog"
                aria-modal="true"
                aria-label="다른 버전으로 바꾸기"
                onSubmit={e => {
                  e.preventDefault();
                  if (selected) void runSwitch(selected);
                }}
              >
                <strong>다른 버전으로 바꾸기</strong>
                <p>
                  {serverLabel} 의 {kindText} <code>{remoteSelected.path}</code> 를 같은 폴더의 <code>versions/{name}@&lt;버전&gt;</code> 중 하나로 바꿉니다.
                  지금 {kindText}(버전 {list ? list.current || '기록 없음' : '...'})은(는) versions 로 옮겨 둡니다.
                </p>
                {pickError && <div className="program-update-error">{pickError}</div>}
                {!list && !pickError && <div className="program-update-muted">버전 목록을 읽는 중...</div>}
                {list && list.versions.length === 0 && (
                  <div className="program-update-muted">versions 폴더에 {name} 의 이전 버전이 없습니다. (업데이트하면 이전 프로그램이 여기에 쌓입니다)</div>
                )}
                {list && list.versions.length > 0 && (
                  <ul className="program-update-versions" role="radiogroup" aria-label="버전">
                    {list.versions.map(v => {
                      const usable = v.type === remoteSelectedKind;
                      return (
                        <li key={v.version}>
                          <label className={usable ? undefined : 'program-update-muted'} title={usable ? v.path : `${kindText}이(가) 아니라 바꿀 수 없습니다`}>
                            <input
                              type="radio"
                              name="version"
                              value={v.version}
                              checked={selected === v.version}
                              disabled={!usable}
                              onChange={() => setVersionPick({ ...versionPick, selected: v.version })}
                            />
                            <span className="program-update-name">{v.version}</span>
                            <span className="program-update-meta">
                              {v.type === 'file' ? `${formatSize(v.size)} · ` : ''}
                              {v.modified}
                            </span>
                          </label>
                        </li>
                      );
                    })}
                  </ul>
                )}
                <p className="program-update-muted">
                  {restartTargets.length > 0
                    ? `바꾼 뒤 다음 프로세스를 재시작합니다: ${restartTargets.map(p => p.label || p.id).join(', ')}`
                    : '재시작할 프로세스를 고르지 않았습니다. (프로세스는 그대로 실행됩니다)'}
                </p>
                <div className="program-update-actions">
                  <button type="button" className="btn btn-secondary" onClick={() => setVersionPick(null)}>
                    취소
                  </button>
                  <button type="submit" className="btn btn-primary" disabled={!selected}>
                    {selected ? `${selected} 로 바꾸기` : '바꾸기'}
                  </button>
                </div>
              </form>
            </div>
          );
        })()}

        {versionAsk && remoteSelected && localSelected && remoteSelectedKind && (() => {
          const name = baseName(remoteSelected.path);
          const kindText = KIND_TEXT[remoteSelectedKind];
          const value = versionAsk.value.trim();
          const invalid = value !== '' && !VERSION_PATTERN.test(value);
          const restartTargets = processes.filter(p => restartIds.has(p.id) && !restartProblem(p));
          const current = versionAsk.current;
          const moveTo = `versions/${name}@${current || 'prev-<날짜-시각>'}`;
          return (
            <div className="program-update-ask-backdrop" onMouseDown={e => e.target === e.currentTarget && setVersionAsk(null)}>
              <form
                className="program-update-ask"
                role="dialog"
                aria-modal="true"
                aria-label="새 버전"
                onSubmit={e => {
                  e.preventDefault();
                  if (value && !invalid) void runUpdate(value);
                }}
              >
                <strong>새 버전</strong>
                <p>
                  {serverLabel} 의 {kindText} <code>{remoteSelected.path}</code> 를 내 PC 의 <code>{localLabel}</code> ({describeLocal(localSelected)}) 로 바꿉니다.
                  {localSelected.name !== name && ` 올라간 ${kindText}의 이름은 서버 쪽 이름(${name})을 따릅니다.`}
                </p>
                <p>
                  지금 버전:{' '}
                  {current === undefined ? '읽는 중...' : current === null ? '읽지 못했습니다' : current || '기록 없음 (처음 버전을 적는 업데이트)'}
                  <br />
                  지금 {kindText}은(는) 같은 폴더의 <code>{moveTo}</code> 로 옮겨 둡니다. (같은 이름이 이미 있으면 뒤에 날짜-시각을 붙입니다)
                </p>
                <label className="program-update-ask-field">
                  <span>
                    새 버전 <em aria-hidden="true">*</em>
                  </span>
                  <input
                    className="input"
                    value={versionAsk.value}
                    onChange={e => setVersionAsk({ ...versionAsk, value: e.target.value })}
                    placeholder="예: 2.01.1"
                    maxLength={40}
                    autoFocus
                    required
                    aria-invalid={invalid}
                  />
                </label>
                {invalid && <div className="program-update-warn">영문 · 숫자로 시작하고 영문 · 숫자 · . _ + - 만 쓸 수 있습니다 (예: 2.01.1, 2.1.0-rc1)</div>}
                <p className="program-update-muted">
                  {restartTargets.length > 0
                    ? `업데이트가 끝나면 다음 프로세스를 재시작합니다: ${restartTargets.map(p => p.label || p.id).join(', ')}`
                    : '재시작할 프로세스를 고르지 않았습니다. (프로세스는 그대로 실행됩니다)'}
                </p>
                <div className="program-update-actions">
                  <button type="button" className="btn btn-secondary" onClick={() => setVersionAsk(null)}>
                    취소
                  </button>
                  <button type="submit" className="btn btn-primary" disabled={!value || invalid}>
                    <Icon name="upload" />
                    업데이트
                  </button>
                </div>
              </form>
            </div>
          );
        })()}
      </div>
    </div>
  );
};

export default ProgramUpdate;
