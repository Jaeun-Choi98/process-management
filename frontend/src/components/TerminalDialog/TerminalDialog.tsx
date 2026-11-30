import React, { useEffect, useRef, useState } from 'react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';
import Icon from '../Icon/Icon';
import { ServerEntry } from '../../types/config';
import { closeTerminal, inputSender, openTerminal, resizeTerminal, streamTerminal } from '../../api/terminal';
import './TerminalDialog.css';

interface TerminalDialogProps {
  server: ServerEntry;
  onClose: () => void;
}

type Phase = { kind: 'connecting' } | { kind: 'connected' } | { kind: 'closed'; message: string };

/** 글자 · 배경색은 디자인 토큰(CSS 변수)에서 읽는다. */
function themeFromTokens(): { fontFamily: string; background: string; foreground: string; cursor: string } {
  const style = getComputedStyle(document.documentElement);
  const token = (name: string) => style.getPropertyValue(name).trim();
  return { fontFamily: token('--font-mono'), background: token('--surface'), foreground: token('--text'), cursor: token('--text') };
}

/**
 * 서버 터미널 창. 서버에 SSH 로그인 셸을 열고, 화면은 xterm.js 로 그린다.
 * vim · top · tail -f · Tab 완성 · Ctrl+C 가 SSH 창과 같이 동작한다.
 * Esc 는 터미널 프로그램(vim 등)에 보내야 하므로 창을 닫지 않는다. 닫기는 × 버튼.
 * 창을 닫으면 셸도 끝난다. (실행 중이던 명령도 함께 끝난다)
 */
const TerminalDialog: React.FC<TerminalDialogProps> = ({ server, onClose }) => {
  const screenRef = useRef<HTMLDivElement>(null);
  const [phase, setPhase] = useState<Phase>({ kind: 'connecting' });
  /** 다시 연결을 누를 때마다 늘려 새 셸을 연다. */
  const [attempt, setAttempt] = useState(0);
  const serverLabel = server.label || server.id;

  useEffect(() => {
    const screen = screenRef.current;
    if (!screen) return;
    const theme = themeFromTokens();
    const term = new Terminal({
      fontFamily: theme.fontFamily,
      fontSize: 13,
      cursorBlink: true,
      scrollback: 5000,
      theme: { background: theme.background, foreground: theme.foreground, cursor: theme.cursor },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(screen);
    fit.fit();
    term.focus();

    const controller = new AbortController();
    let id: string | null = null;
    let cancelled = false;
    const end = (message: string) => {
      if (cancelled) return;
      setPhase({ kind: 'closed', message });
    };

    setPhase({ kind: 'connecting' });
    (async () => {
      try {
        id = await openTerminal(server.id, term.cols, term.rows);
        if (cancelled) {
          closeTerminal(id);
          return;
        }
        const send = inputSender(id, e => end(e.message));
        const terminalId = id;
        term.onData(send);
        term.onResize(({ cols, rows }) => {
          void resizeTerminal(terminalId, cols, rows).catch(() => undefined);
        });
        setPhase({ kind: 'connected' });
        await streamTerminal(id, data => term.write(data), controller.signal);
        end('셸이 끝났습니다.');
      } catch (e) {
        if (controller.signal.aborted) return;
        end(e instanceof Error ? e.message : String(e));
      }
    })();

    // 창 크기가 바뀌면 글자 수를 다시 맞추고 서버에 알린다. (onResize)
    const observer = new ResizeObserver(() => {
      try {
        fit.fit();
      } catch {
        // 창이 닫히는 중이면 크기를 잴 수 없다.
      }
    });
    observer.observe(screen);

    return () => {
      cancelled = true;
      observer.disconnect();
      controller.abort();
      if (id) closeTerminal(id);
      term.dispose();
    };
  }, [server.id, attempt]);

  return (
    <div className="terminal-dialog-backdrop">
      <div className="terminal-dialog" role="dialog" aria-modal="true" aria-label={`터미널 ${serverLabel}`}>
        <header className="terminal-dialog-header">
          <div className="terminal-dialog-title">
            <strong>터미널</strong>
            <span>{serverLabel}</span>
            <span>
              {server.user}@{server.host}
              {server.port && server.port !== 22 ? `:${server.port}` : ''}
            </span>
            <span className={`terminal-dialog-phase terminal-dialog-phase-${phase.kind}`}>
              {phase.kind === 'connecting' ? '연결 중...' : phase.kind === 'connected' ? '연결됨' : '연결이 끊겼습니다'}
            </span>
          </div>
          <button className="btn-icon" onClick={onClose} title="닫기 (셸도 함께 끝납니다)" aria-label="닫기">
            <Icon name="close" />
          </button>
        </header>
        {phase.kind === 'closed' && (
          <div className="terminal-dialog-closed" role="status">
            <span>{phase.message}</span>
            <button className="btn btn-secondary" onClick={() => setAttempt(n => n + 1)}>
              다시 연결
            </button>
          </div>
        )}
        <div className="terminal-dialog-screen" ref={screenRef} />
        <footer className="terminal-dialog-hint">
          {server.user} 계정의 셸입니다. Esc 는 터미널로 전달되므로, 창은 오른쪽 위 × 로 닫습니다. 창을 닫으면 실행 중인 명령도 끝납니다.
        </footer>
      </div>
    </div>
  );
};

export default TerminalDialog;
