import { i18nReady } from './i18n/index';
import { redirectToLogin } from './lib/login-return';
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './index.css'
import App from './App.tsx'

// Check if user is authenticated
const isAuthenticated = () => {
  return !!localStorage.getItem('authToken');
};

// Redirect to login if not authenticated (except for login page)
const ProtectedApp = () => {
  const path = window.location.pathname;

  // Allow access to login page without authentication
  if (path === '/login') {
    return <App />;
  }

  // Redirect to login if not authenticated
  if (!isAuthenticated()) {
    redirectToLogin();
    return null;
  }

  return <App />;
};

const renderApp = () => {
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <ProtectedApp />
    </StrictMode>,
  );
};

// 当前语言包按需加载；等它就绪再挂载，避免首屏先闪回退语言。
// 加载失败也照常挂载，页面会以已内联的 zh-CN 回退显示而不是白屏。
void i18nReady.then(renderApp, renderApp);