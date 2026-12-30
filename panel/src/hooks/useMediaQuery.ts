import { useEffect, useState, useSyncExternalStore } from 'react';

const MOBILE_BREAKPOINT_PX = 768;

export function useMediaQuery(breakpoint: number = MOBILE_BREAKPOINT_PX) {
  const [isMobile, setIsMobile] = useState<boolean>(() => window.innerWidth <= breakpoint);

  useEffect(() => {
    const onResize = () => setIsMobile(window.innerWidth <= breakpoint);
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, [breakpoint]);

  return { isMobile };
}

const coarseScreen = '(pointer: coarse) and (max-width: 1080px)';

function compactAdmin() {
  return document.documentElement.classList.contains('in-phone') ||
    window.innerWidth <= MOBILE_BREAKPOINT_PX || !!window.matchMedia?.(coarseScreen).matches;
}

function watchAdminScreen(update: () => void) {
  const media = window.matchMedia?.(coarseScreen);
  window.addEventListener('resize', update);
  media?.addEventListener?.('change', update);
  return () => {
    window.removeEventListener('resize', update);
    media?.removeEventListener?.('change', update);
  };
}

export function useCompactAdmin() {
  return useSyncExternalStore(watchAdminScreen, compactAdmin);
}
