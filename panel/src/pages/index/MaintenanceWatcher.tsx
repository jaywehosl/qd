import { useEffect, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';

import {
  subscribe,
  getSnapshot,
  pushEvent,
  startBackupReminder,
} from '@/stores/notificationStore';

const TICK_MS = 3600_000;

export default function MaintenanceWatcher() {
  const { t } = useTranslation();
  const { maintenance: m } = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  const since = m.lastBackupAt || m.reminderSince;

  useEffect(() => {
    if (!m.backupReminder) return;
    if (!since) {
      startBackupReminder();
      return;
    }
    function run() {
      if (Date.now() - since >= m.backupIntervalDays * 86400_000) {
        pushEvent('warning', t('pages.notifications.backupDue', { days: m.backupIntervalDays }), 'backup-overdue');
      }
    }
    run();
    const id = window.setInterval(run, TICK_MS);
    return () => window.clearInterval(id);
  }, [m.backupReminder, m.backupIntervalDays, since, t]);

  return null;
}
