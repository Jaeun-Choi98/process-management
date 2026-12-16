import { requestApi } from './client';
import { requireLogin, setToken } from './token';
import { Me, UserEntry } from '../types/config';

const API = `${process.env.PUBLIC_URL}/api`;
const JSON_HEADERS = { 'Content-Type': 'application/json' };

export async function login(user: string, password: string): Promise<Me> {
  const { token, name, admin } = await requestApi<{ token: string } & Me>(`${API}/login`, {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify({ user, password }),
  });
  setToken(token);
  return { name, admin };
}

/** 이 탭에 로그인한 사용자 (새로고침 뒤 관리자인지 다시 알 때) */
export const fetchMe = () => requestApi<Me>(`${API}/me`);

export async function logout(): Promise<void> {
  try {
    await requestApi<void>(`${API}/logout`, { method: 'POST' });
  } finally {
    requireLogin();
  }
}

/** 헤더를 실을 수 없는 내려받기 링크용 1회용 표 (30초 안에 한 번) */
export async function downloadTicket(): Promise<string> {
  const { ticket } = await requestApi<{ ticket: string }>(`${API}/download-ticket`, { method: 'POST' });
  return ticket;
}

/* 사용자 관리 (관리자만) */
export const listUsers = () => requestApi<UserEntry[]>(`${API}/users`);

export const addUser = (id: string, name: string, password: string) =>
  requestApi<UserEntry>(`${API}/users`, { method: 'POST', headers: JSON_HEADERS, body: JSON.stringify({ id, name, password }) });

/** id · password 가 비어 있으면 서버는 그대로 둔다. */
export const updateUser = (key: string, change: { name: string; id: string; password: string }) =>
  requestApi<UserEntry>(`${API}/users/${encodeURIComponent(key)}`, { method: 'PUT', headers: JSON_HEADERS, body: JSON.stringify(change) });

export const deleteUser = (key: string) => requestApi<void>(`${API}/users/${encodeURIComponent(key)}`, { method: 'DELETE' });
