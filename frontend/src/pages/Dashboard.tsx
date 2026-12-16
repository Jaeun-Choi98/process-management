import React, { useCallback, useEffect, useMemo, useState } from 'react';
import Icon from '../components/Icon/Icon';
import Header from '../components/Header/Header';
import TerminalDialog from '../components/TerminalDialog/TerminalDialog';
import ConfigEditor from '../components/ConfigEditor/ConfigEditor';
import LogViewer, { FileRoot } from '../components/LogViewer/LogViewer';
import WatchEditor from '../components/WatchEditor/WatchEditor';
import MarkdownDialog from '../components/MarkdownDialog/MarkdownDialog';
import UsersDialog from '../components/UsersDialog/UsersDialog';
import ProgramUpdate from '../components/ProgramUpdate/ProgramUpdate';
import ProgramInstall from '../components/ProgramInstall/ProgramInstall';
import ServerCard from '../components/ServerCard/ServerCard';
import StatusSidebar, { ServerView } from '../components/StatusSidebar/StatusSidebar';
import { DEFAULT_POLL_INTERVAL_MS, hasCondition } from '../utils/schema';
import { GroupEntry, Me, ProcessConfig, ProcessEntry, ServerEntry, ServerStatus } from '../types/config';
import { useGroupStatus } from '../hooks/useGroupStatus';
import { useProcessConfig } from '../hooks/useProcessConfig';
import './Dashboard.css';

const FOCUSED_CLASS = 'card-focused';

/** 사이드바 아래 안내문 버튼 (public/config 의 md 파일) */
const DOCS = [
  { file: 'README.md', title: '소개 · 사용 방법', icon: 'book' },
  { file: 'API.md', title: 'API 명세 (프론트 · 백엔드)', icon: 'code' },
] as const;

interface DashboardProps {
  /** URL 의 그룹 slug. "all" 이면 전체 그룹 */
  slug: string;
  navigate: (to: string) => void;
  /** 로그인한 사용자 (읽는 중이면 null) */
  me: Me | null;
  onLogout: () => void;
}

const Dashboard: React.FC<DashboardProps> = ({ slug, navigate, me, onLogout }) => {
  const { config, loading, error, reload, refresh, save, apply } = useProcessConfig();
  const [filter, setFilter] = useState('');
  const [editorOpen, setEditorOpen] = useState(false);
  /** 열려 있는 로그 · INI 파일 목록 창 */
  const [fileTarget, setFileTarget] = useState<{ process: ProcessEntry; serverLabel: string; root: FileRoot } | null>(null);
  /** 열려 있는 실행 판단 조건 · 자동 재시작 창 */
  const [watchTarget, setWatchTarget] = useState<{
    process: ProcessEntry;
    serverLabel: string;
    status: ServerStatus['processes'][number] | undefined;
  } | null>(null);
  /** 열려 있는 프로그램 업데이트 창의 서버 */
  const [updateTarget, setUpdateTarget] = useState<ServerEntry | null>(null);
  /** 열려 있는 안내문 팝업 */
  const [doc, setDoc] = useState<(typeof DOCS)[number] | null>(null);
  const [usersOpen, setUsersOpen] = useState(false);
  /** 열려 있는 프로그램 설치 창의 서버 */
  const [installTarget, setInstallTarget] = useState<ServerEntry | null>(null);
  /** 열려 있는 터미널 창의 서버 */
  const [terminalTarget, setTerminalTarget] = useState<ServerEntry | null>(null);
  /** 검색에 가려진 카드를 골랐을 때, 검색을 지우고 다시 그려진 뒤 스크롤할 대상 */
  const [pendingScrollId, setPendingScrollId] = useState<string | null>(null);

  const groups: GroupEntry[] = config?.groups ?? [];
  const currentGroup = groups.find(g => g.slug === slug);
  const slugExists = slug === 'all' || currentGroup !== undefined;
  const status = useGroupStatus(slug, config?.pollIntervalMs ?? DEFAULT_POLL_INTERVAL_MS, config !== null && slugExists);

  // 화면 구조: 그룹 → 서버 → 프로세스. 서버 상태 점은 사이드바와 카드가 같이 쓴다.
  //   빨강: SSH 접속 실패 또는 프로세스가 모두 중지 / 주황: 일부 중지 / 초록: 모두 실행 중 / 회색: 확인 전
  const view: { group: GroupEntry; servers: ServerView[] }[] = (slug === 'all' ? groups : groups.filter(g => g.slug === slug)).map(group => ({
    group,
    servers: (config?.servers ?? [])
      .filter(server => server.group === group.slug)
      .map(server => {
        const processes = (config?.processes ?? []).filter(p => p.server === server.id);
        // 실행 판단 조건이 없는 프로세스는 상태를 확인하지 않으므로 중지로 세지 않는다.
        const checked = processes.filter(hasCondition);
        const serverStatus = status.servers[server.id];
        const stopped =
          serverStatus && !serverStatus.error
            ? checked.filter(p => !serverStatus.processes.find(s => s.id === p.id)?.instances.length).length
            : 0;
        const state =
          !serverStatus ? 'idle'
          : serverStatus.error || (stopped > 0 && stopped === checked.length) ? 'error'
          : stopped > 0 ? 'warn'
          : 'ok';
        return { server, processes, status: serverStatus, stopped, state };
      }),
  }));

  const closeEditor = useCallback(() => setEditorOpen(false), []);
  /**
   * 설정 창은 최신 설정을 읽은 뒤 연다. 다른 사용자 · 다른 탭이 바꾼 내용 위에서 편집해야
   * 저장할 때 '그 사이 바뀌었다(409)' 로 막히지 않는다. 읽지 못하면 지금 화면의 설정으로 연다.
   */
  const openEditor = async () => {
    try {
      await refresh();
    } catch {
      // 저장할 때 서버가 다시 확인한다.
    }
    setEditorOpen(true);
  };
  const closeFiles = useCallback(() => setFileTarget(null), []);
  const closeWatch = useCallback(() => setWatchTarget(null), []);
  const closeUpdate = useCallback(() => setUpdateTarget(null), []);
  const closeInstall = useCallback(() => setInstallTarget(null), []);
  const closeTerminalDialog = useCallback(() => setTerminalTarget(null), []);
  const closeDoc = useCallback(() => setDoc(null), []);
  const closeUsers = useCallback(() => setUsersOpen(false), []);
  /** 화면 밖(설치 · 자동 조건)에서 설정이 바뀌면 서버가 돌려준 설정으로 바꾸고 상태를 다시 읽는다. */
  const applyConfig = useCallback(
    (next: ProcessConfig) => {
      apply(next);
      status.refresh();
    },
    [apply, status]
  );
  // 상태 새로고침마다 새 배열이 되면 업데이트 창의 재시작 체크가 초기화되므로 설정이 바뀔 때만 다시 만든다.
  const updateProcesses = useMemo(
    () => (updateTarget ? (config?.processes ?? []).filter(p => p.server === updateTarget.id) : []),
    [config, updateTarget]
  );

  // 다른 그룹으로 이동하면 검색을 지운다.
  useEffect(() => setFilter(''), [slug]);

  /**
   * 사이드바에서 고른 서버 카드(또는 그룹 제목)로 스크롤한다. 카드는 잠깐 강조한다.
   * 검색으로 숨겨져 있으면(카드는 그려지지 않고, 빈 그룹은 display: none) 검색을 지우고 다시 시도한다.
   */
  const scrollToElement = useCallback((domId: string, clearFilterIfHidden = true) => {
    const el = document.getElementById(domId);
    if (!el || el.offsetParent === null) {
      if (clearFilterIfHidden) {
        setFilter('');
        setPendingScrollId(domId);
      }
      return;
    }

    el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    if (!el.classList.contains('server-card')) return;

    el.focus({ preventScroll: true });
    // 같은 카드를 연달아 눌러도 애니메이션이 다시 재생되도록 클래스를 뗐다 붙인다.
    el.classList.remove(FOCUSED_CLASS);
    void el.offsetWidth;
    el.classList.add(FOCUSED_CLASS);
    el.addEventListener('animationend', () => el.classList.remove(FOCUSED_CLASS), { once: true });
  }, []);

  useEffect(() => {
    if (pendingScrollId === null) return;
    setPendingScrollId(null);
    scrollToElement(pendingScrollId, false);
  }, [pendingScrollId, scrollToElement]);

  const lowerFilter = filter.toLowerCase();
  const matches = (...texts: (string | undefined)[]) => texts.some(text => text?.toLowerCase().includes(lowerFilter));

  return (
    <div>
      <Header groups={groups} currentSlug={slug} navigate={navigate} me={me} onOpenUsers={() => setUsersOpen(true)} onLogout={onLogout} />
      <div className="page">
        <div className="dashboard-layout">
          {config && (
            <StatusSidebar
              view={view}
              onSelect={scrollToElement}
              footer={DOCS.map(d => (
                <button key={d.file} type="button" className="status-sidebar-link" onClick={() => setDoc(d)}>
                  <Icon name={d.icon} />
                  {d.title}
                </button>
              ))}
            />
          )}

          <div className="dashboard-main">
            <div className="dashboard-toolbar">
              <h1 className="page-title dashboard-title">{slug === 'all' ? '전체' : (currentGroup?.name ?? slug)}</h1>
              <div className="dashboard-toolbar-actions">
                <input
                  className="input dashboard-search"
                  type="text"
                  placeholder="서버 / 호스트 / 프로세스 검색..."
                  value={filter}
                  onChange={e => setFilter(e.target.value)}
                />
                <button className="btn btn-secondary" onClick={openEditor} disabled={config === null}>
                  <Icon name="settings" />
                  설정
                </button>
                <button className="btn btn-primary" onClick={status.refresh} disabled={config === null || !slugExists}>
                  {status.loading ? '확인 중...' : <><Icon name="refresh" />새로고침</>}
                </button>
              </div>
            </div>


            {error && (
              <div className="api-error">
                {error}{' '}
                <button className="btn btn-secondary" onClick={reload}>
                  다시 시도
                </button>
              </div>
            )}
            {status.error && <div className="api-error">{status.error}</div>}

            {config && !slugExists && (
              <div className="dashboard-empty">
                '{slug}' 그룹이 없습니다.{' '}
                <a href="/all" onClick={e => { e.preventDefault(); navigate('/all'); }}>
                  전체 보기
                </a>
              </div>
            )}
            {!loading && config && slugExists && view.every(v => v.servers.length === 0) && (
              <div className="dashboard-empty">등록된 서버가 없습니다. 설정에서 그룹 · 서버 · 프로세스를 추가하세요.</div>
            )}

            {view.map(({ group, servers }) => (
              <section key={group.slug} className="server-group" id={`server-group-${group.slug}`}>
                {slug === 'all' && (
                  <h2 className="server-group-title">
                    <a href={`/${group.slug}`} onClick={e => { e.preventDefault(); navigate(`/${group.slug}`); }}>
                      {group.name}
                    </a>
                    <span className="server-group-count">{servers.length}</span>
                  </h2>
                )}
                <div className={`server-grid${slug === 'all' ? '' : ' server-grid-wide'}`}>
                  {servers.map(({ server, processes, status: serverStatus, state }) => {
                    // 검색: 그룹 · 서버로 걸리면 프로세스를 모두, 프로세스로 걸리면 일치하는 프로세스만 보여준다.
                    const serverMatches = matches(group.name, server.id, server.label, server.host);
                    const shown = serverMatches ? processes : processes.filter(p => matches(p.id, p.label, p.matchName, p.matchArgs, p.matchRegex));
                    if (!serverMatches && shown.length === 0) return null;
                    return (
                      <ServerCard
                        key={server.id}
                        server={server}
                        processes={shown}
                        status={serverStatus}
                        state={state}
                        onOpenFiles={(process, root) => setFileTarget({ process, serverLabel: server.label || server.id, root })}
                        onEditWatch={(process, processStatus) => setWatchTarget({ process, serverLabel: server.label || server.id, status: processStatus })}
                        onActionDone={status.refresh}
                        onUpdateProgram={() => setUpdateTarget(server)}
                        onInstallProgram={() => setInstallTarget(server)}
                        onOpenTerminal={() => setTerminalTarget(server)}
                        onConfigSaved={applyConfig}
                      />
                    );
                  })}
                </div>
              </section>
            ))}
          </div>
        </div>
      </div>

      {editorOpen && config && <ConfigEditor config={config} scope={slugExists ? slug : 'all'} onSave={save} onClose={closeEditor} />}
      {fileTarget && (
        <LogViewer process={fileTarget.process} serverLabel={fileTarget.serverLabel} root={fileTarget.root} onClose={closeFiles} />
      )}
      {watchTarget && (
        <WatchEditor
          process={watchTarget.process}
          serverLabel={watchTarget.serverLabel}
          status={watchTarget.status}
          onSaved={next => {
            apply(next);
            status.refresh();
          }}
          onClose={closeWatch}
        />
      )}
      {doc && <MarkdownDialog file={doc.file} title={doc.title} icon={doc.icon} onClose={closeDoc} />}
      {usersOpen && me?.admin && <UsersDialog onClose={closeUsers} />}
      {installTarget && (
        <ProgramInstall
          server={installTarget}
          onInstalled={() => {
            void refresh().catch(() => undefined);
            status.refresh();
          }}
          onConfigSaved={applyConfig}
          onClose={closeInstall}
        />
      )}
      {terminalTarget && <TerminalDialog server={terminalTarget} onClose={closeTerminalDialog} />}
      {updateTarget && (
        <ProgramUpdate
          server={updateTarget}
          processes={updateProcesses}
          onRestarted={status.refresh}
          onClose={closeUpdate}
        />
      )}
    </div>
  );
};

export default Dashboard;
