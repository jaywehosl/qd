import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from 'react';
import type { ComponentType } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import {
  BellOutlined,
  CloudServerOutlined,
  CrownOutlined,
} from '@ant-design/icons';
import { Button } from '@/components/ds';

import { useMetricsPanel } from '@/layouts/MetricsPanelContext';
import { prefetchRoute } from '@/routes';
import { useNotifications } from '@/pages/index/useNotifications';
import { subscribe as notifSubscribe, getSnapshot as notifSnapshot } from '@/stores/notificationStore';
import { useHeaderActions } from '@/layouts/header-actions-context';
import { LanguageSelector, ThemeCycleButton } from '@/layouts/HeaderButtons';
import { useTheme } from '@/hooks/useTheme';
import WindowButtons from '@/components/ui/WindowButtons';
import BrandMark from '@/components/ui/BrandMark';
import { useClientState } from '@/hooks/useClientState';
import { phone } from '@/lib/phone';
import {
  ClientsIcon,
  GroupsIcon,
  NodesIcon,
  SettingsIcon,

} from '@/components/ui';
type IconName = 'team' | 'groups' | 'setting' | 'cluster';

const iconByName: Record<IconName, ComponentType> = {
  team: ClientsIcon,
  groups: GroupsIcon,
  setting: SettingsIcon,

  cluster: NodesIcon,
};

export default function AppSidebar() {
  const { t } = useTranslation();
  const { state: link } = useClientState();
  const { isDark, isUltra, cycleTheme, follow } = useTheme();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const { open: metricsOpen, toggle: toggleMetrics, notifyOpen, toggleNotify, setOpen, setNotifyOpen, setBackupOpen } = useMetricsPanel();
  const headerActions = useHeaderActions();
  const onPhone = !!phone();

  const notifyActive = useSyncExternalStore(notifSubscribe, notifSnapshot, notifSnapshot).active;
  const notifyCount = useNotifications().length + notifyActive.length;

  const [clickedKey, setClickedKey] = useState<string | null>(null);
  useEffect(() => { setClickedKey(null); }, [pathname]);
  const routeKey = useMemo(() => (pathname === '/panel' ? '/panel/clients' : pathname), [pathname]);
  const activeKey = clickedKey ?? routeKey;

  const onLogoClick = useCallback(() => {
    toggleMetrics();
  }, [toggleMetrics]);

  const tabs = useMemo<{ key: string; icon: IconName; title: string }[]>(() => [
    { key: '/panel/clients', icon: 'team', title: t('menu.clients') },
    { key: '/panel/groups', icon: 'groups', title: t('menu.groups') },
    { key: '/panel/nodes', icon: 'cluster', title: t('menu.nodes') },
    { key: '/panel/settings', icon: 'setting', title: t('menu.settings') },
  ], [t]);

  const navItems = tabs;

  const openLink = useCallback((key: string) => {
    if (onPhone) { setOpen(false); setNotifyOpen(false); }
    setClickedKey(key);
    navigate(key, { viewTransition: true });
  }, [navigate, onPhone, setOpen, setNotifyOpen]);



  return (
    <header className={`antigravity-header ${metricsOpen ? 'metrics-open' : ''}`}>
      <div className="header-container">
        <div className="header-left">
          <button type="button" className="brand-block" data-drag="off" onClick={onLogoClick}
            aria-label={t('menu.dashboard')} aria-expanded={metricsOpen} title={t('menu.dashboard')}>
            <BrandMark
              state={link?.connected ? 'on' : link && link.nodes.reachable === 0 ? 'error' : 'off'}
              exit={!!link?.egress && link?.allowExit !== false}
            />
            {onPhone && <span className="admin-overview">{t('adminSearch.overview')}</span>}
          </button>
        </div>

        <div className="header-center">
          <nav className="header-nav-list-container">
            <ul className="header-nav-list">
              {navItems.map((tab) => {
                const Icon = iconByName[tab.icon];
                const isActive = tab.key === activeKey;
                return (
                  <li key={tab.key} className="header-nav-item-wrapper">
                    <button
                      type="button"
                      className={`nav-menu-item ${isActive ? 'is-active' : ''}`}
                      aria-label={tab.title}
                      aria-current={isActive ? 'page' : undefined}
                      onPointerEnter={() => prefetchRoute(tab.key)}
                      onClick={() => openLink(tab.key)}
                    >
                      <Icon />
                      <span>{onPhone && tab.icon === 'setting' ? t('adminSearch.settings') : tab.title}</span>
                    </button>
                  </li>
                );
              })}
              {onPhone && (
                <li className="header-nav-item-wrapper">
                  <button
                    type="button"
                    className="nav-menu-item"
                    aria-label={t('client.menu.back')}
                    onClick={() => navigate('/client', { viewTransition: true })}
                  >
                    <CrownOutlined />
                    <span>{t('adminSearch.client')}</span>
                  </button>
                </li>
              )}
            </ul>
          </nav>
        </div>

        <div className="header-right">
          {headerActions && headerActions.dirty && (
            <div className="header-save-actions">
              {headerActions.onDiscard && (
                <Button danger disabled={headerActions.busy} onClick={headerActions.onDiscard}>
                  {headerActions.discardText}
                </Button>
              )}
              <Button variant="primary" loading={headerActions.busy} onClick={headerActions.onSave}>
                {headerActions.saveText}
              </Button>
            </div>
          )}
          <div className="win-tray" data-drag="off">
          <Button
            className="client-admin-btn"
            onPointerEnter={() => prefetchRoute('/client')}
            onClick={() => navigate('/client', { viewTransition: true })}
          >
            {t('client.menu.back')}
          </Button>
          {onPhone && (
            <button type="button" className="sidebar-theme-cycle" aria-label={t('pages.index.backupTitle')}
              onClick={() => setBackupOpen(true)}>
              <CloudServerOutlined />
            </button>
          )}
          <button
            type="button"
            className={`sidebar-theme-cycle sidebar-bell ${notifyOpen ? 'is-active' : ''}`}
            aria-expanded={notifyOpen}
            aria-label={t('menu.notifications', { defaultValue: 'Notifications' })}
            title={t('menu.notifications', { defaultValue: 'Notifications' })}
            onClick={toggleNotify}
          >
            <BellOutlined />
            {notifyCount > 0 && (
              <span className="notif-badge">{notifyCount > 99 ? '99+' : notifyCount}</span>
            )}
          </button>
          {!(onPhone && follow) && (
            <ThemeCycleButton
              id="theme-cycle"
              isDark={isDark}
              isUltra={isUltra}
              onCycle={() => cycleTheme('theme-cycle')}
              ariaLabel={t('menu.theme')}
            />
          )}
          <LanguageSelector />
          <WindowButtons />
          </div>
        </div>
      </div>

    </header>
  );
}
