import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import dayjs from 'dayjs';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import { Alert, Button } from '@/components/ds';
import { useMetricsPanel } from '@/layouts/MetricsPanelContext';
import { HttpUtil } from '@/utils';
import { faultText } from '@/lib/notice';
import NodeProblems from '@/components/NodeProblems';

function NoticeLines({ lines }: { lines: string[] }) {
  const { t } = useTranslation();
  const [expanded, setExpanded] = useState(false);
  const extra = lines.length - 3;
  return (
    <>
      <div className="backup-detail">{(expanded ? lines : lines.slice(0, 3)).join('\n')}</div>
      {extra > 0 && (
        <Button size="sm" variant="text" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
          {expanded ? t('adminSearch.less') : t('adminSearch.more', { n: extra })}
        </Button>
      )}
    </>
  );
}

export default function PanelNotice() {
  const { t } = useTranslation();
  const { nodes, refetch } = useNodesQuery();
  const { setBackupOpen } = useMetricsPanel();
  const [saving, setSaving] = useState(false);
  const [reading, setReading] = useState(false);
  const change = nodes.find((n) => n.editNotice)?.editNotice;
  const exclusions = nodes.find((n) => n.exclusions)?.exclusions;
  const live = nodes.filter((n) => n.online);
  const missing = nodes.filter((n) => n.online === false);
  const membershipPending = nodes.some((n) => n.membershipPending);
  const local = live.find((n) => n.localCopy)?.localCopy;
  const busy = live.filter((n) => n.busy || n.pendingUntil);
  const splitRestore = live.some((n) => n.restoreSplit);
  const versions = new Map<number, string>();
  const sameRevision = live.some((n) => {
    if (n.mismatch || n.pendingUntil || !n.digest || n.revision === undefined) return false;
    const digest = versions.get(n.revision);
    versions.set(n.revision, n.digest);
    return !!digest && digest !== n.digest;
  });
  const joining = live.some((n) => n.joining);
  const differing = splitRestore || live.some((n) => n.mismatch || n.digest !== live[0]?.digest || n.revision !== live[0]?.revision);
  const unread = live.filter((n) => n.restoreUnread && n.restore?.ref && n.uid);
  if (!busy.length && !differing && !unread.length && !missing.length && !local && !change && !membershipPending && !exclusions) return null;
  const detail = busy.length ? busy.map((n) => {
    const action = n.pendingUntil ? 'restore' : n.busy;
    return [n.tag, t('pages.nodes.busy.' + action), n.actor].filter(Boolean).join(' · ');
  }) : live.map((n) => [
    n.tag, n.joining ? t('pages.nodes.statusValues.joining') : n.revision, n.digest?.slice(0, 8),
    n.restoreSplit && n.restore ? t('pages.index.receipt.' + n.restore.state) : undefined,
    n.change?.actor, n.change?.device.slice(0, 8),
  ].filter((s) => s !== undefined).join(' · '));
  if (!busy.length && local) detail.unshift([t('pages.index.localBackup'), local.revision, local.digest.slice(0, 8)].join(' · '));

  const split = unread.some(({ restore, restoreSplit }) => restoreSplit || live.some((n) =>
    n.restore?.ref === restore?.ref && n.restore?.state !== 'pending' && n.restore?.state !== restore?.state));
  const outcomes = new Map<string, string[]>();
  for (const n of unread) {
    const r = n.restore;
    if (!r) continue;
    const label = [
      dayjs(r.finished || r.at).format('DD.MM HH:mm'), r.actor, r.device?.slice(0, 8),
      t('pages.index.receipt.' + r.state), r.reason && t('pages.index.restoreReason.' + r.reason),
    ].filter(Boolean).join(' · ');
    const names = outcomes.get(label) ?? [];
    names.push(n.tag || n.address || String(n.id));
    outcomes.set(label, names);
  }

  async function acknowledge() {
    setSaving(true);
    try {
      const refs = Object.fromEntries(unread.map((n) => [n.uid!, n.restore!.ref]));
      const result = await HttpUtil.post('/panel/api/server/restore/seen', refs);
      if (result.success) await refetch();
    } finally {
      setSaving(false);
    }
  }

  async function markRead(path: string, notice: unknown) {
    setReading(true);
    try {
      await HttpUtil.post(path, notice, { silent: true });
      await refetch();
    } finally {
      setReading(false);
    }
  }

  return (
    <div className="panel-notice">
      {exclusions && (
        <>
          <Alert tone="warning" title={t('pages.nodes.exclusions')}
            description={<NoticeLines lines={exclusions.nodes.map((n) =>
              [n.tag, n.address, n.uid.slice(0, 8), 'r' + n.revision].filter(Boolean).join(' · '))} />} />
          <div className="backup-actions">
            <Button size="sm" onClick={() => setBackupOpen(true)}>{t('pages.index.backupTitle')}</Button>
            <Button size="sm" variant="text" loading={reading} onClick={() => void markRead('/panel/api/nodes/exclusions/seen', { ref: exclusions.ref })}>
              {t('pages.index.restoreRead')}
            </Button>
          </div>
        </>
      )}
      {missing.length > 0 && (
        <Alert
          tone="warning"
          title={t(live.length ? 'pages.nodes.partialNetwork' : 'pages.nodes.networkOffline')}
          description={<NodeProblems items={missing.map((n) => ({
            name: n.tag || n.address || String(n.id),
            reason: faultText(n.code, t, n.lastError),
          }))} />}
        />
      )}
      {membershipPending ? <Alert tone="warning" title={faultText('A114', t)} /> : (busy.length > 0 || differing || local) && (
        <Alert
          tone="warning"
          title={t(busy.length ? 'pages.nodes.readOnly' : splitRestore ? 'adminSearch.splitRestore'
            : joining ? 'faults.A110' : sameRevision ? 'pages.nodes.sameRevision' : differing ? 'pages.nodes.different' : 'pages.nodes.unverifiedCopy')}
          description={<NoticeLines key={busy.length ? 'busy' : 'different'} lines={detail} />}
        />
      )}
      {unread.length > 0 && (
        <Alert
          tone={split || unread.some((n) => n.restore?.state !== 'confirmed') ? 'warning' : 'success'}
          title={t(split ? 'pages.index.restoreSplit' : 'pages.index.restoreNotice')}
          description={<div className="backup-detail">
            {Array.from(outcomes, ([label, tags]) => <p key={label}>{tags.join(', ')} · {label}</p>)}
          </div>}
        />
      )}
      {(local || differing || missing.length > 0 || unread.length > 0 || busy.some((n) => n.pendingUntil)) && (
        <div className="backup-actions">
          <Button size="sm" onClick={() => setBackupOpen(true)}>{t(sameRevision ? 'pages.nodes.compareCopies' : 'pages.index.backupTitle')}</Button>
          {unread.length > 0 && (
            <Button size="sm" variant="text" loading={saving} onClick={() => void acknowledge()}>{t('pages.index.restoreRead')}</Button>
          )}
        </div>
      )}
      {change && (
        <>
          <Alert
            tone={change.unknown || change.missing || change.skipped || change.retirement ? 'warning' : 'success'}
            title={t(change.unknown ? 'pages.index.awaitEdit' : 'pages.index.checkedEdit')}
            description={<div className="backup-detail">
              <p>{[
                dayjs(change.at).format('DD.MM HH:mm'),
                t('pages.index.areas.' + (change.action.startsWith('network.') ? 'settings' : change.action.split('.')[0])),
                'r' + change.revision,
              ].join(' · ')}</p>
              <p>{t('pages.index.editSummary', { ...change })}</p>
              {change.retirement && <p>{t(change.retirementSkipped ? 'pages.index.disableSkipped' : 'pages.index.disableUnknown', { node: change.retirement })}</p>}
            </div>}
          />
          <div className="backup-actions">
            <Button size="sm" onClick={() => setBackupOpen(true, change.ref)}>{t('pages.index.operations')}</Button>
            <Button size="sm" variant="text" loading={reading} onClick={() => void markRead('/panel/api/server/operations/seen', change)}>{t('pages.index.restoreRead')}</Button>
          </div>
        </>
      )}
    </div>
  );
}
