import React, { useCallback, useEffect, useState } from 'react';
import Dashboard from './pages/Dashboard';
import Login from './pages/Login';
import { fetchMe, logout } from './api/auth';
import { AUTH_REQUIRED_EVENT, getToken } from './api/token';
import { Me } from './types/config';

/**
 * 로그인: 이 탭에 토큰이 없으면(새 탭 · 새 브라우저) 로그인 화면을 보여준다.
 * API 가 401 을 돌려주면(만료 · Go 서버 재시작) 다시 로그인 화면으로 간다. 주소(/uw 등)는 그대로 둔다.
 *
 * 경로 라우팅: /all 은 전체 그룹, /uw 처럼 그룹 slug 경로는 그 그룹만 보여준다. ( / 는 /all 로 이동 )
 * Go 서버는 확장자 없는 경로를 모두 index.html 로 돌려주므로 새로고침 · 주소 직접 입력도 된다.
 */
function App(): React.ReactElement {
  const [pathname, setPathname] = useState(window.location.pathname);
  const [loggedIn, setLoggedIn] = useState(() => getToken() !== '');
  /** 로그인한 사용자. 새로고침하면 토큰만 남으므로 /api/me 로 다시 읽는다. */
  const [me, setMe] = useState<Me | null>(null);

  useEffect(() => {
    if (!loggedIn || me) return;
    let cancelled = false;
    // 실패(401)하면 requestApi 가 로그인 화면으로 보낸다. 다른 오류면 이름 · 관리자 버튼 없이 화면을 쓴다.
    fetchMe()
      .then(result => !cancelled && setMe(result))
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [loggedIn, me]);

  useEffect(() => {
    const onAuthRequired = () => {
      setLoggedIn(false);
      setMe(null);
    };
    window.addEventListener(AUTH_REQUIRED_EVENT, onAuthRequired);
    return () => window.removeEventListener(AUTH_REQUIRED_EVENT, onAuthRequired);
  }, []);

  useEffect(() => {
    const onPopState = () => setPathname(window.location.pathname);
    window.addEventListener('popstate', onPopState);
    return () => window.removeEventListener('popstate', onPopState);
  }, []);

  const navigate = useCallback((to: string) => {
    if (to === window.location.pathname) return;
    window.history.pushState(null, '', to);
    setPathname(to);
    window.scrollTo(0, 0);
  }, []);

  const slug = decodeURIComponent(pathname.split('/')[1] ?? '') || 'all';
  useEffect(() => {
    if (pathname === '/') window.history.replaceState(null, '', '/all');
  }, [pathname]);

  return (
    <div className="App">
      {loggedIn
        ? <Dashboard slug={slug} navigate={navigate} me={me} onLogout={() => { void logout(); }} />
        : <Login onLogin={result => { setMe(result); setLoggedIn(true); }} />}
    </div>
  );
}

export default App;
