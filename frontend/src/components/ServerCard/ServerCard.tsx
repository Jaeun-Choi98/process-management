import React, { useState } from 'react';
import Icon from '../Icon/Icon';
import { ProcessConfig, ProcessEntry, ServerEntry, ServerStatus, WatchStatus } from '../../types/config';
import { ServerState } from '../StatusSidebar/StatusSidebar';
import { FileRoot } from '../LogViewer/LogViewer';
import { requestApi } from '../../api/client';
import { detectStarted, fetchRunning, saveConditionFrom, startProcess } from '../../api/startDetect';
import { baseDirOf, describeCondition, effectivePatterns, hasCondition, scriptPath } from '../../utils/schema';
import './ServerCard.css';

type ProcessStatus = ServerStatus['processes'][number];

interface ServerCardProps {
  server: ServerEntry;
  /** 이 서버의 프로세스 (검색으로 걸러진 목록) */
  processes: ProcessEntry[];
  /** 아직 한 번도 확인하지 않았으면 undefined */
  status: ServerStatus | undefined;
  /** 상태 점 색 (사이드바와 같은 값) */
  state: ServerState;
  /** 로그 · INI 파일 목록 창을 연다. */
  onOpenFiles: (process: ProcessEntry, root: FileRoot) => void;
  /** 실행 판단 조건 · 자동 재시작 창을 연다. */
  onEditWatch: (process: ProcessEntry, status: ProcessStatus | undefined) => void;
  /** 시작 · 중지가 끝나면 호출한다. (상태 새로고침) */
  onActionDone: () => void;
  /** 프로그램 업데이트 창을 연다. */
  onUpdateProgram: () => void;
  /** 프로그램 설치 창을 연다. */
  onInstallProgram: () => void;
  /** 서버 터미널 창을 연다. */
  onOpenTerminal: () => void;
  /** 실행 판단 조건을 자동으로 정해 저장하면 서버가 돌려준 전체 설정으로 호출한다. */
  onConfigSaved: (config: ProcessConfig) => void;
}

/** 아래에서 process 를 프로세스 항목 이름으로 쓰므로 환경 변수는 여기서 읽어 둔다. */
const PROCESSES_API = `${process.env.PUBLIC_URL}/api/processes`;

type Action = 'start' | 'stop' | 'restart';
const ACTION_TEXT: Record<Action, string> = { start: '시작', stop: '중지', restart: '재시작' };

/** 자동 재시작 배지의 글자 · 색 · 설명. 자동 재시작을 켜지 않았으면 null */
const autoRestartBadge = (process: ProcessEntry, watch: WatchStatus | undefined, running: boolean) => {
  if (!process.autoRestart || !watch) return null;
  const detail = [
    `조건: ${describeCondition(process)}`,
    `자동 시작 ${watch.restarts}회${watch.lastRestartAt ? ` · 마지막 ${new Date(watch.lastRestartAt).toLocaleString()}` : ''}`,
    watch.lastError && `오류: ${watch.lastError}`,
  ]
    .filter(Boolean)
    .join('\n');
  if (watch.paused && watch.gaveUp)
    return { text: '자동 재시작 멈춤', kind: 'error', title: `시작 스크립트를 연달아 실행했지만 프로세스가 뜨지 않아 멈췄습니다. 원인을 고친 뒤 시작 · 재시작하면 다시 켜집니다.\n${detail}` };
  if (watch.paused) return { text: '자동 재시작 멈춤', kind: 'muted', title: `화면에서 중지해 멈췄습니다. 시작 · 재시작하면 다시 켜집니다.\n${detail}` };
  if (watch.lastError) return { text: '자동 재시작 오류', kind: 'error', title: detail };
  if (!running) return { text: '중지됨 · 재시작 대기', kind: 'warn', title: detail };
  return { text: watch.restarts > 0 ? `자동 재시작 ${watch.restarts}회` : '자동 재시작', kind: 'ok', title: detail };
};

/** 서버 하나의 SSH 접속 상태와, 그 서버에서 확인한 프로세스별 실행 상태 · 로그 · 시작/중지 버튼 */
const ServerCard: React.FC<ServerCardProps> = ({ server, processes, status, state: serverState, onOpenFiles, onEditWatch, onActionDone, onUpdateProgram, onInstallProgram, onOpenTerminal, onConfigSaved }) => {
  /** 프로세스 id → 진행 중인 동작 */
  const [busy, setBusy] = useState<Record<string, Action>>({});
  const [message, setMessage] = useState<{ kind: 'error' | 'info'; text: string } | null>(null);

  const runAction = async (process: ProcessEntry, action: Action) => {
    const name = process.label || process.id;
    const pauseNote = action === 'stop' && process.autoRestart ? '\n자동 재시작은 다시 시작할 때까지 멈춥니다.' : '';
    if (action !== 'start' && !window.confirm(`${server.label || server.id} 의 ${name} 을(를) ${ACTION_TEXT[action]}할까요?${pauseNote}`)) return;

    setBusy(prev => ({ ...prev, [process.id]: action }));
    setMessage(null);
    try {
      const result = await requestApi<{ message: string }>(
        `${PROCESSES_API}/${encodeURIComponent(process.id)}/${action}`,
        { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }
      );
      setMessage({ kind: 'info', text: `${name}: ${result.message}` });
    } catch (e) {
      setMessage({ kind: 'error', text: `${name} ${ACTION_TEXT[action]} 실패: ${e instanceof Error ? e.message : String(e)}` });
    } finally {
      setBusy(({ [process.id]: _, ...rest }) => rest);
      onActionDone();
    }
  };

  /**
   * 실행 판단 조건이 없는 프로세스의 첫 시작: 시작 전후 ps 를 비교해 새로 뜬 프로세스로 조건을 정한다.
   * 하나로 좁히지 못하면 [조건] 에서 고르도록 안내한다.
   */
  const startAndDetect = async (process: ProcessEntry) => {
    const name = process.label || process.id;
    if (
      !window.confirm(
        `${name} 은(는) 실행 판단 조건이 없어 이미 실행 중인지 알 수 없습니다.\n` +
          '시작한 뒤 새로 뜬 프로세스로 조건을 자동으로 정합니다. 시작할까요?'
      )
    ) {
      return;
    }
    setBusy(prev => ({ ...prev, [process.id]: 'start' }));
    setMessage(null);
    try {
      const before = await fetchRunning(server.id);
      await startProcess(process.id);
      const folder = (process.startScript ?? '').slice(0, (process.startScript ?? '').lastIndexOf('/'));
      const { picked, candidates } = await detectStarted(server.id, before, folder);
      if (picked) {
        onConfigSaved(await saveConditionFrom(process.id, picked, false));
        setMessage({ kind: 'info', text: `${name}: 시작했고, 실행 판단 조건을 정했습니다 (${picked.command})` });
      } else {
        setMessage({
          kind: 'error',
          text:
            candidates.length > 0
              ? `${name}: 시작했지만 새로 뜬 프로세스가 여러 개입니다. [조건] 의 '실행 중인 프로세스에서 고르기' 로 정하세요.`
              : `${name}: 시작했지만 새로 뜬 프로세스를 찾지 못했습니다. 로그를 확인하세요.`,
        });
      }
    } catch (e) {
      setMessage({ kind: 'error', text: `${name} 시작 실패: ${e instanceof Error ? e.message : String(e)}` });
    } finally {
      setBusy(({ [process.id]: _, ...rest }) => rest);
      onActionDone();
    }
  };

  // 실행 판단 조건이 없는 프로세스는 상태를 확인하지 않으므로 세지 않는다.
  const checked = processes.filter(hasCondition);
  const runningCount = checked.filter(p => status?.processes.find(s => s.id === p.id)?.instances.length).length;

  return (
    <section className="server-card" id={`server-card-${server.id}`} tabIndex={-1}>
      <header className="server-card-header">
        <span className={`status-dot status-${serverState}`} />
        <span className="server-card-label">{server.label || server.id}</span>
        <span className="server-card-host" title={`ssh ${server.user}@${server.host}:${server.port ?? 22}`}>
          {server.user}@{server.host}
          {server.port && server.port !== 22 ? `:${server.port}` : ''}
        </span>
        <span className="server-card-summary">
          {status && !status.error && `실행 ${runningCount}/${checked.length}`}
        </span>
        <button className="btn-text" onClick={onInstallProgram} title="내 PC 의 프로그램 폴더를 이 서버에 새로 설치하고 프로세스로 등록합니다">
          프로그램 설치
        </button>
        <button className="btn-text" onClick={onUpdateProgram} title="서버의 폴더 · 파일을 내 PC 의 것으로 바꿉니다">
          프로그램 업데이트
        </button>
        <button className="btn-text" onClick={onOpenTerminal} title={`이 서버에 ${server.user} 계정으로 접속한 터미널을 엽니다`}>
          터미널
        </button>
      </header>

      {status?.error && <div className="server-card-error">{status.error}</div>}
      {message && <div className={`server-card-message server-card-message-${message.kind}`}>{message.text}</div>}

      {processes.length === 0 ? (
        <div className="server-card-placeholder">등록된 프로세스가 없습니다.</div>
      ) : (
        // 내용이 아무리 길어도 카드 밖으로 나가지 않게, 넘치면 표만 가로로 스크롤한다.
        <div className="server-card-table-wrap">
          <table className="server-card-table">
            <thead>
              <tr>
                <th>프로세스</th>
                <th>PID</th>
                <th className="server-card-num">CPU</th>
                <th className="server-card-num">MEM</th>
                <th>실행 시간</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {processes.map(listed => {
                // 시작 스크립트를 파일 이름만 적었으면 서버 기본 폴더 기준 전체 경로로 바꿔 쓴다. (로그 · INI 기본 폴더도 이 기준)
                const process = { ...listed, startScript: scriptPath(listed.startScript, baseDirOf(server)) };
                const processStatus = status?.processes.find(s => s.id === process.id);
                const instances = processStatus?.instances ?? [];
                const running = instances.length > 0;
                // 실행 판단 조건이 없으면 상태를 확인하지 않는다. (설정에서 막 추가한 프로세스)
                const configured = hasCondition(process);
                // 접속 실패 · 첫 확인 전에는 실행 여부를 알 수 없다.
                const known = configured && status !== undefined && !status.error;
                const state = !known ? 'idle' : running ? 'ok' : 'error';
                const action = busy[process.id];
                const badge = known ? autoRestartBadge(process, processStatus?.watch, running) : null;
              // 로그 · INI 버튼: 실제로 쓰는 패턴(비워 두면 시작 스크립트 폴더 기준)을 마우스를 올리면 보여준다.
              const logPatterns = effectivePatterns(process, 'log');
              const iniPatterns = effectivePatterns(process, 'ini');

                return (
                  <tr key={process.id} className={`server-card-row-${state}`}>
                    <td>
                      <div className="server-card-process" title={`${process.label || process.id}\n조건: ${describeCondition(process)}`}>
                        <span className={`status-dot status-${action ? 'loading' : state}`} />
                        <span className="server-card-process-name">{process.label || process.id}</span>
                        {known && !running && <span className="server-card-badge">STOPPED</span>}
                        {!configured && (
                          <button className="server-card-badge server-card-badge-muted" onClick={() => onEditWatch(process, processStatus)} title="실행 판단 조건이 없어 상태를 확인하지 않습니다 (눌러서 등록)">
                            조건 없음
                          </button>
                        )}
                      </div>
                      {badge && (
                        <button
                          className={`server-card-watch server-card-watch-${badge.kind}`}
                          title={`${badge.title}\n(눌러서 바꾸기)`}
                          onClick={() => onEditWatch(process, processStatus)}
                        >
                          <Icon name="refresh" />
                          {badge.text}
                        </button>
                      )}
                    </td>
                    {/* PID 가 여러 개면 첫 번째만 보이고 나머지는 개수로 줄인다. (전체는 마우스를 올리면 보인다) */}
                    <td className="server-card-mono" title={instances.map(i => `${i.pid}: ${i.command}`).join('\n')}>
                      {running ? instances[0].pid : '-'}
                      {instances.length > 1 && <span className="server-card-more"> +{instances.length - 1}</span>}
                    </td>
                    <td className="server-card-num">{running ? `${instances.reduce((sum, i) => sum + i.cpu, 0).toFixed(1)}%` : '-'}</td>
                    <td className="server-card-num">{running ? `${instances.reduce((sum, i) => sum + i.mem, 0).toFixed(1)}%` : '-'}</td>
                    <td className="server-card-mono">{running ? instances[0].elapsed : '-'}</td>
                    <td>
                      <div className="server-card-actions">
                        {action ? (
                          <span className="server-card-busy">{ACTION_TEXT[action]} 중...</span>
                        ) : (
                          <>
                            <button className="btn-text" onClick={() => onOpenFiles(process, 'log')} disabled={logPatterns.patterns.length === 0} title={logPatterns.problem ?? logPatterns.patterns.join('\n')}>
                              로그
                            </button>
                            <button
                              className="btn-text"
                              onClick={() => onOpenFiles(process, 'ini')}
                              disabled={iniPatterns.patterns.length === 0}
                              title={iniPatterns.problem ?? iniPatterns.patterns.join('\n')}
                            >
                              INI
                            </button>
                            <button
                              className="btn-text"
                              onClick={() => onEditWatch(process, processStatus)}
                              title={`실행 판단 조건 · 자동 재시작\n${describeCondition(process)}`}
                            >
                              조건
                            </button>
                            {!configured && status && !status.error && process.startScript && (
                              <button
                                className="btn-text btn-text-ok"
                                onClick={() => startAndDetect(process)}
                                title={`${process.startScript}\n처음 시작하면 새로 뜬 프로세스로 실행 판단 조건을 자동으로 정합니다`}
                              >
                                시작
                              </button>
                            )}
                            {known && !running && (
                              <button className="btn-text btn-text-ok" onClick={() => runAction(process, 'start')} disabled={!process.startScript} title={process.startScript || '시작 스크립트가 등록되지 않았습니다'}>
                                시작
                              </button>
                            )}
                            {known && running && (
                              <>
                                <button className="btn-text" onClick={() => runAction(process, 'restart')} disabled={!process.startScript} title={process.startScript || '시작 스크립트가 등록되지 않았습니다'}>
                                  재시작
                                </button>
                                <button className="btn-text btn-text-danger" onClick={() => runAction(process, 'stop')} title={`PID ${instances.map(i => i.pid).join(' ')} 에 SIGTERM`}>
                                  중지
                                </button>
                              </>
                            )}
                          </>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
};

export default ServerCard;
