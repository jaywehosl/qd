import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { useLocation, useNavigate } from 'react-router-dom';
import {
  SettingOutlined,
  BellOutlined,
  GlobalOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';

import { Alert, Button, Card } from '@/components/ds';
import { Spin, VerticalTabs } from '@/components/ui';
import BackToTop from '@/components/ui/BackToTop';
import { useTheme } from '@/hooks/useTheme';
import { useSettingsController } from '@/layouts/settings-controller-context';
import PreferencesTab from './PreferencesTab';
import DnsTab from './DnsTab';
import DatapathTab from './DatapathTab';
import NotificationsTab from '@/pages/appearance/NotificationsTab';
const tabSlugs = ['preferences', 'dns', 'datapath', 'notifications'];

function scrollTarget() {
  return document.getElementById('content-layout') as HTMLElement;
}

export default function SettingsPage() {
  const { t } = useTranslation();
  const { isDark, isUltra } = useTheme();
  const navigate = useNavigate();

  const {
    allSetting,
    updateSetting,
    fetched,
    available, paused, dirty, spinning, conflicts, unconfirmed, invalid,
    requestSave, resolveConflict, discard, refreshSettings, dismissWarning,
  } = useSettingsController();

  const display = (value: string | number | boolean) =>
    typeof value === 'boolean' ? t('pages.index.changes.' + value) : String(value) || '—';

  const tabItems = useMemo(() => [
    { key: 'preferences', label: t('pages.settings.preferences'), icon: <SettingOutlined /> },
    { key: 'dns', label: t('pages.settings.dns', { defaultValue: 'DNS' }), icon: <GlobalOutlined /> },
    { key: 'datapath', label: t('pages.settings.datapath'), icon: <ThunderboltOutlined /> },
    { key: 'notifications', label: t('pages.settings.notifications'), icon: <BellOutlined /> },
  ], [t]);

  const location = useLocation();
  const slug = location.hash.replace(/^#/, '');
  const activeSlug = tabSlugs.includes(slug) ? slug : 'preferences';

  const pageClass = useMemo(
    () => ['settings-page', isDark && 'is-dark', isUltra && 'is-ultra'].filter(Boolean).join(' '),
    [isDark, isUltra],
  );

  const categoryBody = useMemo(() => {
    switch (activeSlug) {
      case 'notifications': return <NotificationsTab />;
      case 'dns': return <DnsTab allSetting={allSetting} updateSetting={updateSetting} />;
      case 'datapath': return <DatapathTab allSetting={allSetting} updateSetting={updateSetting} />;
      default: return <PreferencesTab allSetting={allSetting} updateSetting={updateSetting} />;
    }
  }, [activeSlug, allSetting, updateSetting]);

  return (
    <div className={pageClass}>
      <div className="content-shell">
        <div id="content-layout" className="content-area">
          <Spin spinning={!fetched} delay={200} description={t('loading')} size="large">
            {!fetched ? (
              <div className="loading-spacer" />
            ) : (
              <div className="panel-page">
                <BackToTop target={scrollTarget} visibilityHeight={200} />

                <div className="section-header">
                  <h2>{t('menu.panelSettings', { defaultValue: 'Panel Settings' })}</h2>
                </div>

                <div className="page-stack">
                  {!available && (
                    <Alert tone="warning" title={t('pages.settings.unavailable')} description={(
                      <div className="settings-change-actions">
                        <Button size="sm" onClick={() => void refreshSettings()}>{t('refresh')}</Button>
                      </div>
                    )} />
                  )}
                  {unconfirmed && (
                    <Alert tone="warning" title={t('pages.settings.restartUnverified')} description={(
                      <div className="settings-change-actions">
                        <span>{unconfirmed}</span>
                        <Button size="sm" onClick={dismissWarning}>{t('close')}</Button>
                      </div>
                    )} />
                  )}
                  {conflicts.length > 0 && (
                    <Alert tone="warning" title={t('pages.settings.changedElsewhere')} description={(
                      <div className="settings-change-list">
                        {conflicts.map((item) => (
                          <div key={item.field}>
                            <strong>{t('pages.index.fields.' + item.field, { defaultValue: item.field })}</strong>
                            <div>{t('pages.settings.oldValue', { value: display(item.before) })}</div>
                            <div>{t('pages.settings.networkValue', { value: display(item.current) })}</div>
                            <div>{t('pages.settings.localValue', { value: display(item.next) })}</div>
                          </div>
                        ))}
                        <div className="settings-change-actions">
                          <Button size="sm" onClick={() => resolveConflict(false)}>{t('pages.settings.useNetwork')}</Button>
                          <Button size="sm" variant="primary" onClick={() => resolveConflict(true)}>{t('pages.settings.useMine')}</Button>
                        </div>
                      </div>
                    )} />
                  )}
                  {dirty && (paused || invalid) && !spinning && conflicts.length === 0 && (
                    <Alert tone="warning" title={t('pages.settings.notSaved')} description={(
                      <div className="settings-change-actions">
                        {invalid && <span>{invalid}</span>}
                        <Button size="sm" onClick={discard}>{t('pages.settings.discard')}</Button>
                        {!invalid && <Button size="sm" variant="primary" onClick={requestSave}>{t('pages.settings.retrySave')}</Button>}
                      </div>
                    )} />
                  )}
                  <div className="inb-roles">
                    <VerticalTabs
                      items={tabItems}
                      activeKey={activeSlug}
                      onChange={(key) => navigate(`#${key}`)}
                    />
                  </div>

                  {(available || activeSlug === 'notifications') && (
                    <Card style={{ minHeight: 450 }}>
                      <div className="qd-page-swap" key={activeSlug}>
                        {categoryBody}
                      </div>
                    </Card>
                  )}
                </div>
              </div>
            )}
          </Spin>
        </div>
      </div>
    </div>
  );
}
