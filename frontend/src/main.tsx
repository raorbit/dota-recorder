import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { installWailsBridge } from './api/wails-bridge';
import './fonts';
import './styles/tokens.css';

const container = document.getElementById('root');
if (!container) {
  throw new Error('Root element #root not found');
}

await installWailsBridge();

createRoot(container).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
