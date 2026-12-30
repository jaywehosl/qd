import { useEffect, useRef, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import { useQuery } from '@tanstack/react-query';
import { z } from 'zod';

import { HttpUtil } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { subscribe, getSnapshot, pushEvent } from '@/stores/notificationStore';

const POLL_MS = 60000;

const LastOnlineMapSchema = z.record(z.string(), z.number());
type LastOnlineMap = z.infer<typeof LastOnlineMapSchema>;

export default function ClientOfflineWatcher() {
  const { t } = useTranslation();
  const { sensors } = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  const cfg = sensors.clientOffline;
  const enabled = !!cfg?.enabled;
  const firing = useRef(new Set<string>());

  const { data, dataUpdatedAt, isFetchedAfterMount, isError } = useQuery<LastOnlineMap>({
    queryKey: ['notif', 'clientLastOnline'],
    queryFn: async () => {
      const msg = await HttpUtil.get('/panel/api/clients/lastOnline', undefined, { silent: true });
      const v = parseMsg(msg, LastOnlineMapSchema, 'clients/lastOnline');
      return v?.obj ?? {};
    },
    enabled,
    refetchInterval: POLL_MS,
    refetchIntervalInBackground: false,
    staleTime: 0,
  });

  useEffect(() => {
    if (!enabled || !data || !isFetchedAfterMount || isError) return;
    const thresholdMs = cfg.threshold * 3600000;
    const now = Date.now();
    Object.entries(data).forEach(([tag, ts]) => {
      const over = ts > 0 && now - ts >= thresholdMs;
      if (over && !firing.current.has(tag)) {
        firing.current.add(tag);
        const hours = Math.floor((now - ts) / 3600000);
        pushEvent('warning', t('pages.notifications.clientAway', { tag, hours, threshold: cfg.threshold }), `client:${tag}`);
      } else if (!over) {
        firing.current.delete(tag);
      }
    });
  }, [enabled, data, dataUpdatedAt, isFetchedAfterMount, isError, cfg?.threshold, t]);

  return null;
}
