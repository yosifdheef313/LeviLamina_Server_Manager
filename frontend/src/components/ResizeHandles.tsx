import React, { useEffect, useState } from 'react';
import { WindowIsMaximised } from '../../wailsjs/runtime/runtime';

type ResizeEdge =
  | 'n-resize'
  | 's-resize'
  | 'e-resize'
  | 'w-resize'
  | 'ne-resize'
  | 'nw-resize'
  | 'se-resize'
  | 'sw-resize';

/**
 * Provides scale-accurate frameless window resize borders and corners in Wails v2.
 * Wails's default desktop/main.js compares unscaled `window.outerWidth` to CSS-zoomed
 * `e.clientX`, which breaks right/bottom edge resizing whenever GUI scale != 100%.
 */
export const ResizeHandles: React.FC = () => {
  const [isMaximized, setIsMaximized] = useState(false);

  useEffect(() => {
    const wailsFlags = (window as any)?.wails?.flags;
    if (wailsFlags && typeof window !== 'undefined') {
      // Take over edge hit-testing so zoom != 100% never misfires Wails's unscaled check.
      try {
        Object.defineProperty(wailsFlags, 'enableResize', {
          get: () => false,
          set: () => {},
          configurable: true,
        });
      } catch {
        wailsFlags.enableResize = false;
      }
    }

    const syncMax = async () => {
      try {
        if (typeof WindowIsMaximised === 'function') {
          setIsMaximized(Boolean(await WindowIsMaximised()));
        }
      } catch {
        // running outside Wails WebView2
      }
    };

    syncMax();
    window.addEventListener('resize', syncMax);
    return () => window.removeEventListener('resize', syncMax);
  }, []);

  if (isMaximized) return null;

  const startResize = (edge: ResizeEdge) => (e: React.MouseEvent) => {
    if (e.button !== 0) return;
    const invoke = (window as any)?.WailsInvoke;
    if (typeof invoke === 'function') {
      e.preventDefault();
      e.stopPropagation();
      invoke(`resize:${edge}`);
    }
  };

  const edgeThick = 'calc(6px / var(--gui-scale, 1))';
  const cornerSize = 'calc(11px / var(--gui-scale, 1))';
  const baseStyle: React.CSSProperties = {
    position: 'fixed',
    zIndex: 2147483000,
    background: 'transparent',
  };

  return (
    <>
      <div className="wails-no-drag" onMouseDown={startResize('n-resize')} style={{ ...baseStyle, top: 0, left: cornerSize, right: cornerSize, height: edgeThick, cursor: 'n-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('s-resize')} style={{ ...baseStyle, bottom: 0, left: cornerSize, right: cornerSize, height: edgeThick, cursor: 's-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('w-resize')} style={{ ...baseStyle, top: cornerSize, bottom: cornerSize, left: 0, width: edgeThick, cursor: 'w-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('e-resize')} style={{ ...baseStyle, top: cornerSize, bottom: cornerSize, right: 0, width: edgeThick, cursor: 'e-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('nw-resize')} style={{ ...baseStyle, top: 0, left: 0, width: cornerSize, height: cornerSize, cursor: 'nw-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('ne-resize')} style={{ ...baseStyle, top: 0, right: 0, width: cornerSize, height: cornerSize, cursor: 'ne-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('sw-resize')} style={{ ...baseStyle, bottom: 0, left: 0, width: cornerSize, height: cornerSize, cursor: 'sw-resize' }} />
      <div className="wails-no-drag" onMouseDown={startResize('se-resize')} style={{ ...baseStyle, bottom: 0, right: 0, width: cornerSize, height: cornerSize, cursor: 'se-resize' }} />
    </>
  );
};
