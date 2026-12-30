import { useEffect, useRef, type MouseEvent, type PointerEvent } from 'react';

export function useHold(delay = 450) {
  const active = useRef<{ id: number; x: number; y: number; timer: number } | null>(null);
  const ignoreClick = useRef(false);

  function stop() {
    if (!active.current) return;
    window.clearTimeout(active.current.timer);
    active.current = null;
  }

  useEffect(() => {
    const cancel = () => {
      if (active.current) ignoreClick.current = true;
      stop();
    };
    window.addEventListener('blur', cancel);
    window.addEventListener('scroll', cancel, true);
    document.addEventListener('visibilitychange', cancel);
    return () => {
      stop();
      window.removeEventListener('blur', cancel);
      window.removeEventListener('scroll', cancel, true);
      document.removeEventListener('visibilitychange', cancel);
    };
  }, []);

  return (onTap: () => void, onHold: () => void) => ({
    onPointerDown: (e: PointerEvent) => {
      stop();
      ignoreClick.current = e.button !== 0 || e.isPrimary === false;
      if (ignoreClick.current) return;
      const element = e.currentTarget;
      const timer = window.setTimeout(() => {
        active.current = null;
        ignoreClick.current = true;
        if (element.isConnected) onHold();
      }, delay);
      active.current = { id: e.pointerId, x: e.clientX, y: e.clientY, timer };
    },
    onPointerMove: (e: PointerEvent) => {
      const touch = active.current;
      if (touch && touch.id === e.pointerId && Math.hypot(e.clientX - touch.x, e.clientY - touch.y) > 10) {
        ignoreClick.current = true;
        stop();
      }
    },
    onPointerUp: stop,
    onPointerLeave: stop,
    onPointerCancel: () => { ignoreClick.current = true; stop(); },
    onContextMenu: (e: MouseEvent) => e.preventDefault(),
    onClick: (e: MouseEvent) => {
      if (e.detail === 0 || !ignoreClick.current) onTap();
      ignoreClick.current = false;
    },
  });
}
