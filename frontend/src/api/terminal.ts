import { requestApi } from './client';
import { getToken, requireLogin } from './token';

/**
 * 서버 터미널 API. 열기 → 출력 받기(창을 닫을 때까지 이어지는 응답) · 입력 보내기 · 크기 바꾸기 → 닫기.
 * 출력 응답이 끝나면(창을 닫음 · 탭을 닫음) Go 서버도 SSH 셸을 닫는다.
 */
const API = `${process.env.PUBLIC_URL}/api`;

/** 한 번에 보내는 입력 글자 수. 한글 3바이트 기준으로 서버 한도(64KB) 안에 들어오게 한다. */
const INPUT_CHUNK = 16 * 1024;

export async function openTerminal(serverId: string, cols: number, rows: number): Promise<string> {
  const { id } = await requestApi<{ id: string }>(`${API}/servers/${encodeURIComponent(serverId)}/terminal`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ cols, rows }),
  });
  return id;
}

/**
 * 터미널 출력을 받아 onData 로 넘긴다. 셸이 끝나면 돌아오고, signal 로 멈추면 AbortError 를 던진다.
 * EventSource 는 로그인 헤더를 실을 수 없어 fetch 의 스트림 응답으로 받는다.
 */
export async function streamTerminal(id: string, onData: (data: Uint8Array) => void, signal: AbortSignal): Promise<void> {
  const token = getToken();
  const response = await fetch(`${API}/terminals/${id}/output`, {
    cache: 'no-store',
    headers: token ? { Authorization: `Bearer ${token}` } : {},
    signal,
  });
  if (!response.ok || !response.body) {
    if (response.status === 401) requireLogin();
    const body = (response.headers.get('content-type') ?? '').includes('application/json') ? await response.json() : null;
    throw new Error(body?.error ?? `http ${response.status} ${response.statusText}`);
  }
  const reader = response.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    if (value) onData(value);
  }
}

/**
 * 키 입력을 보내는 함수를 만든다. 요청을 동시에 여러 개 보내면 순서가 바뀔 수 있으므로
 * 하나씩 보내고, 보내는 동안 들어온 입력은 모아서 다음에 보낸다.
 */
export function inputSender(id: string, onError: (error: Error) => void): (data: string) => void {
  let pending = '';
  let sending = false;
  const flush = async () => {
    if (sending || pending === '') return;
    sending = true;
    const data = pending.slice(0, INPUT_CHUNK);
    pending = pending.slice(data.length);
    try {
      await requestApi<void>(`${API}/terminals/${id}/input`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/octet-stream' },
        body: new Blob([data]),
      });
    } catch (e) {
      pending = '';
      onError(e instanceof Error ? e : new Error(String(e)));
    } finally {
      sending = false;
    }
    void flush();
  };
  return data => {
    pending += data;
    void flush();
  };
}

export async function resizeTerminal(id: string, cols: number, rows: number): Promise<void> {
  await requestApi<void>(`${API}/terminals/${id}/resize`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ cols, rows }),
  });
}

/** 창을 닫을 때 부른다. 페이지를 떠나는 중에도 보내지도록 keepalive 를 쓴다. */
export function closeTerminal(id: string): void {
  const token = getToken();
  void fetch(`${API}/terminals/${id}`, {
    method: 'DELETE',
    keepalive: true,
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  }).catch(() => undefined);
}
