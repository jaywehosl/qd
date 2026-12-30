import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';

import { Button, Dialog } from '@/components/ds';
import { AdminSearch } from '@/components/ui/AdminSearch';
import { IntlUtil } from '@/utils';
import { useAllClients } from '@/hooks/useClients';
import { useFormSeed } from '@/hooks/useFormSeed';
import { useClientAction } from './useClientAction';

interface BlockedDevicesModalProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onChanged: () => void;
}

export default function BlockedDevicesModal({ open, onOpenChange, onChanged }: BlockedDevicesModalProps) {
  const { t } = useTranslation();
  const [search, setSearch] = useState('');
  useFormSeed(open, '', () => setSearch(''));
  const { data, error, isFetching, refetch } = useAllClients(open);
  const rows = useMemo(() => (data ?? []).flatMap(({ id, uid, editBase, tag, devices }) =>
    (devices ?? []).filter((d) => d.blocked).map((device) => ({
      id, uid, editBase, tag, device, key: [uid, id, device.fingerprint].join('|'),
    }))), [data]);
  const { asking, busy, confirm } = useClientAction(open, [data?.[0]?.editBase, search].join('|'), onChanged);
  const needle = search.trim().toLowerCase();
  const visible = rows.filter(({ tag, device: d }) => !needle ||
    [tag, d.fingerprint, d.model, d.platform, d.kind, d.version, d.ip].some((value) => value?.toLowerCase().includes(needle)));

  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title={t('pages.clients.blockedDevices')}
      confirmLoading={!!busy}
      autoHeight
    >
      <div className="ms">
        {error ? (
          <div className="ms-error" role="alert">
            <span>{error.message}</span>
            <Button loading={isFetching} onClick={() => void refetch()}>{t('refresh')}</Button>
          </div>
        ) : !data || (isFetching && !rows.length) ? (
          <div role="status">{t('loading')}</div>
        ) : !rows.length ? (
          <div className="ms-empty">{t('pages.clients.noBlockedDevices')}</div>
        ) : (
          <div className="ms-items" aria-busy={isFetching}>
            <AdminSearch label={t('pages.clients.blockedSearch')} value={search} onChange={setSearch} />
            {!visible.length && <div className="ms-empty">{t('noData')}</div>}
            {visible.map((row) => {
              const { device: d, key } = row;
              return (
                <div key={key} className="ms-item">
                  <div className="ms-item__top">
                    <span className="ms-item__name">{d.model || d.platform || d.fingerprint.slice(0, 12)}</span>
                    <span className="ms-item__owner">{row.tag}</span>
                  </div>
                  <span className="ms-item__line">
                    {[d.platform, d.kind, d.version || t('pages.clients.noVersion')].filter(Boolean).join(' · ')}
                  </span>
                  <span className="ms-item__line is-mono">
                    {[d.ip, d.fingerprint.slice(0, 12)].filter(Boolean).join(' · ')}
                  </span>
                  <span className="ms-item__line">
                    {t('pages.clients.lastSeen')}: {d.lastSeen ? IntlUtil.formatDate(d.lastSeen) : '—'}
                  </span>
                  <div className="ms-item__acts">
                    <Button size="sm" loading={busy === key} disabled={!!busy || isFetching}
                      onClick={() => void confirm(key, row, 'devices/block', { fingerprint: d.fingerprint, blocked: false })}>
                      {t(asking === key ? 'pages.clients.confirmShort' : 'pages.clients.unblockDevice')}
                    </Button>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>
    </Dialog>
  );
}
