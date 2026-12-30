import { useEffect } from 'react';
import { Navigate, Outlet, useLocation } from 'react-router-dom';
import AppSidebar from '@/layouts/AppSidebar';
import PanelNotice from '@/components/PanelNotice';
import { MetricsPanelProvider } from '@/layouts/MetricsPanelContext';
import { SettingsControllerProvider } from '@/layouts/SettingsController';
import { HeaderActionsProvider } from '@/layouts/header-actions-context';
import { BusyOverlayProvider } from '@/layouts/BusyOverlayProvider';
import MetricsPanel from '@/pages/index/MetricsPanel';
import NotificationsBar from '@/pages/index/NotificationsBar';
import SensorWatcher from '@/pages/index/SensorWatcher';
import ClientOfflineWatcher from '@/pages/index/ClientOfflineWatcher';
import MaintenanceWatcher from '@/pages/index/MaintenanceWatcher';
import { useWebSocketBridge } from '@/api/websocketBridge';
import { usePageTitle } from '@/hooks/usePageTitle';
import { useTheme } from '@/hooks/useTheme';
import { useCompactAdmin } from '@/hooks/useMediaQuery';
import { warmModules } from '@/lib/warmup';

export default function PanelLayout() {
  const revoked = useWebSocketBridge();
  usePageTitle();
  const { isDark, isUltra } = useTheme();
  const compact = useCompactAdmin();
  const { pathname } = useLocation();

  useEffect(() => {
    warmModules('admin');
    warmModules('client');
  }, []);

  useEffect(() => {
    const reset = () => {
      document.getElementById('content-layout')?.scrollTo({ top: 0 });
      window.scrollTo({ top: 0 });
    };
    reset();
    const raf = requestAnimationFrame(reset);
    return () => cancelAnimationFrame(raf);
  }, [pathname]);
  
  if (revoked) return <Navigate to="/client" replace />;
  const pageClass = ['panel-app-wrapper', compact && 'is-compact', isDark && 'is-dark', isUltra && 'is-ultra'].filter(Boolean).join(' ');

  return (
    <div className={pageClass}>
      <MetricsPanelProvider>
        <BusyOverlayProvider>
          <HeaderActionsProvider>
              <SettingsControllerProvider>
              
                <div className="topbar-shell">
                  <AppSidebar />
                </div>
                <MetricsPanel />
                <NotificationsBar />
                <SensorWatcher />
                <ClientOfflineWatcher />
                <MaintenanceWatcher />
                <div className="panel-main-content">
                  <PanelNotice />
                  <Outlet />
                </div>
              
              </SettingsControllerProvider>
          </HeaderActionsProvider>
        </BusyOverlayProvider>
      </MetricsPanelProvider>
    </div>
  );
}
