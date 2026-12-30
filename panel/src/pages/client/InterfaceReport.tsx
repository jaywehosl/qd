import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useQuery } from '@tanstack/react-query';
import { ApartmentOutlined, RightOutlined } from '@ant-design/icons';
import { z } from 'zod';
import { Button, Dialog, Tag, toast } from '@/components/ds';
import { ClipboardManager, HttpUtil } from '@/utils';

const count = z.number().int().nonnegative();
const snapshot = z.object({
  at: count,
  interfaces: z.array(z.object({
    index: count, index6: count, mtu: count, ipv4: count, ipv6: count, local6: count,
    gateway4: z.boolean(), gateway6: z.boolean(), overlap: z.boolean(),
  })),
  capture: z.object({
    since: count, ended: count, changes: count, changedAt: count,
    captured4: count, captured6: count, last4: count, last6: count,
    bound: count, fallback: count, missing: count, missingAt: count,
    failed: count, failedAt: count,
  }).optional(),
});

const prefix = 'client.settings.interfaces.';
const date = (ms: number) => new Date(ms).toLocaleString();

export default function InterfaceReport() {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const { data, error, isFetching, refetch } = useQuery({
    queryKey: ['client', 'diagnostics', 'interfaces'],
    enabled: open,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    staleTime: 0,
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const result = await HttpUtil.get('/client/api/diagnostics/interfaces', undefined, { silent: true, signal });
      if (!result?.success) throw new Error(result?.msg || t('somethingWentWrong'));
      const parsed = snapshot.safeParse(result.obj);
      if (!parsed.success) throw new Error(t('somethingWentWrong'));
      return parsed.data;
    },
  });
  const held = data?.capture;

  async function copy() {
    if (!data || isFetching || error) return;
    if (await ClipboardManager.copyText(JSON.stringify(data, null, 2))) toast.success(t('copied'));
    else toast.error(t('somethingWentWrong'));
  }

  function metric(label: string, value: number, when = 0, warn = false) {
    return (
      <div className="iface-row">
        <dt>{t(prefix + label)}{when > 0 && <small>{t(prefix + 'when', { date: date(when) })}</small>}</dt>
        <dd>{warn && value > 0 ? <Tag tone="warning">{value.toLocaleString()}</Tag> : value.toLocaleString()}</dd>
      </div>
    );
  }

  return (
    <>
      <button type="button" className="cset-link" onClick={() => setOpen(true)}>
        <span className="cset-link__lead"><ApartmentOutlined aria-hidden /></span>
        <span className="cset-link__text">{t(prefix + 'title')}</span>
        <RightOutlined aria-hidden className="cset-link__go" />
      </button>
      <Dialog
        open={open}
        title={t(prefix + 'title')}
        width={520}
        autoHeight
        onOpenChange={setOpen}
        footer={(
          <div className="iface-actions">
            <Button loading={isFetching} onClick={() => void refetch()}>{t('refresh')}</Button>
            <Button variant="primary" disabled={!data || isFetching || !!error} onClick={() => void copy()}>
              {t(prefix + 'copy')}
            </Button>
          </div>
        )}
      >
        {isFetching ? <p role="status">{t('loading')}</p> : error ? (
          <p role="alert" className="ms-error">{error.message}</p>
        ) : data && (
          <div className="iface-report">
            <p>{t(prefix + 'time', { date: date(data.at) })}</p>
            {!data.interfaces.length && <span>{t(prefix + 'empty')}</span>}
            {data.interfaces.map((item) => {
              const ids = [...new Set([item.index, item.index6].filter(Boolean))].join(' / ');
              const gateways = [item.gateway4 && 'IPv4', item.gateway6 && 'IPv6'].filter(Boolean).join(' · ');
              return (
                <section key={ids}>
                  <header>
                    <strong>{t(prefix + 'link', { id: ids })}</strong>
                    <Tag>MTU {item.mtu}</Tag>
                  </header>
                  <dl>
                    {metric('addresses', item.ipv4 + item.local6 + item.ipv6)}
                    <div className="iface-row"><dt>IPv4</dt><dd>{item.ipv4}</dd></div>
                    {metric('local', item.local6)}
                    {metric('other6', item.ipv6)}
                    <div className="iface-row"><dt>{t(prefix + 'gateway')}</dt><dd>{gateways || t(prefix + 'none')}</dd></div>
                  </dl>
                  {item.overlap && <div role="alert" className="ms-error">{t(prefix + 'overlap')}</div>}
                </section>
              );
            })}
            <p>{t(prefix + 'note')}</p>
            {held && (
              <section>
                <strong>{t(prefix + (held.ended ? 'last' : 'now'))}</strong>
                <small>{date(held.since)}{held.ended > 0 && ' – ' + date(held.ended)}</small>
                <dl>
                  <div className="iface-row">
                    <dt>{t(prefix + 'captured')}</dt>
                    <dd>IPv4 · {held.captured4.toLocaleString()}<br />IPv6 · {held.captured6.toLocaleString()}</dd>
                  </div>
                  <div className="iface-row">
                    <dt>{t(prefix + 'lastLink')}</dt>
                    <dd>IPv4 · {held.last4 || '—'}<br />IPv6 · {held.last6 || '—'}</dd>
                  </div>
                  {metric('changes', held.changes, held.changedAt)}
                  {metric('bound', held.bound)}
                  {metric('fallback', held.fallback)}
                  {metric('missing', held.missing, held.missingAt, true)}
                  {metric('failed', held.failed, held.failedAt, true)}
                </dl>
              </section>
            )}
            <p>{t(prefix + 'privacy')}</p>
          </div>
        )}
      </Dialog>
    </>
  );
}
