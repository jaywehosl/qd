import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import dayjs from 'dayjs';
import { Alert, Button, Tag } from '@/components/ds';
import { HttpUtil } from '@/utils';
import { DifferenceDetails, type Difference } from './DifferenceDetails';

type Stamp = { revision: number; digest: string };

function stamp(value: Stamp) {
  return 'r' + value.revision + ' · ' + value.digest.slice(0, 8);
}

type Outcome = Stamp & {
  nodes: string[];
  state: string;
  reason?: string;
  before?: Stamp;
  discarded?: Stamp;
  details?: Difference[];
  finished?: number;
};

type Entry = {
  ref: string;
  actor: string;
  at: number;
  device: string;
  action: string;
  retirement?: string;
  retirementSkipped?: boolean;
  details?: Difference[];
  results: Outcome[];
};

type History = { entries: Entry[]; missing: string[]; device: string };

export default function OperationHistory({ onBack, focus }: { onBack: () => void; focus?: string }) {
  const { t } = useTranslation();
  const [limit, setLimit] = useState(20);
  const { data, error, isFetching, refetch } = useQuery({
    queryKey: ['panel', 'operations'],
    queryFn: async ({ signal }) => {
      const result = await HttpUtil.get<History>('/panel/api/server/operations', undefined, { signal, silent: true });
      if (!result.success || !result.obj) throw new Error(result.msg || t('somethingWentWrong'));
      return result.obj;
    },
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  });

  const entries = data?.entries ?? [];
  const selected = focus && entries.find((entry) => entry.ref === focus);
  const ordered = selected ? [selected, ...entries.filter((entry) => entry !== selected)] : entries;

  function label(action: string) {
    if (action === 'sync' || action === 'restore') return t('pages.nodes.busy.' + action);
    const area = action.startsWith('network.') ? 'settings' : action.split('.')[0];
    return t('pages.index.areas.' + area);
  }

  return (
    <div className="backup-list">
      <div className="backup-actions">
        <Button onClick={onBack}>{t('pages.index.backToBackup')}</Button>
        <Button variant="text" loading={isFetching} onClick={() => void refetch()}>{t('refresh')}</Button>
      </div>
      <p className="backup-description">{t('pages.index.operationsNote')}</p>
      {error && <Alert tone="error" title={error.message} />}
      {!!data?.missing.length && (
        <Alert tone="warning" title={t('pages.index.operationsMissing')} description={data.missing.join(', ')} />
      )}
      {data && !data.entries.length && !data.missing.length && <p>{t('pages.index.noRecord')}</p>}
      {ordered.slice(0, limit).map((entry) => {
        const split = new Set(entry.results.map((r) => r.state)).size > 1;
        const device = entry.device === data?.device ? t('pages.index.thisDevice')
          : t('pages.index.otherDevice', { device: entry.device.slice(0, 8) });
        return (
          <section className="operation-entry" key={entry.ref}>
            <div className="operation-header">
              <strong>{label(entry.action)}</strong>
              <time>{dayjs(entry.at).format('DD.MM.YYYY HH:mm:ss')}</time>
            </div>
            <div className="backup-detail">{[entry.actor, entry.device && device].filter(Boolean).join(' · ')}</div>
            {entry.retirement && <Alert tone="warning" title={t(entry.retirementSkipped ? 'pages.index.disableSkipped' : 'pages.index.disableUnknown', { node: entry.retirement })} />}
            {split && <b>{t('pages.index.checkNodes')}</b>}
            {entry.results.map((result, i) => (
              <div className="operation-outcome" key={i}>
                <Tag tone={result.state === 'confirmed' ? 'success' : 'warning'}>
                  {result.state === 'not_applied' && entry.action !== 'restore'
                    ? t('pages.index.editNotApplied') : t('pages.index.receipt.' + result.state)}
                </Tag>
                <span>
                  {['unknown', 'not_applied', 'skipped'].includes(result.state)
                    ? t('pages.index.editTarget') + ' '
                    : result.before?.digest && stamp(result.before) + ' → '}
                  {stamp(result)}
                </span>
                {entry.action === 'restore' && !!result.finished && <time>{dayjs(result.finished).format('HH:mm:ss')}</time>}
                <div className="backup-detail">{result.nodes.join(', ')}{result.reason && ' · ' + t('pages.index.restoreReason.' + result.reason)}</div>
                {result.discarded && <b className="backup-detail">{t('pages.index.discardedChanges', { version: stamp(result.discarded) })}</b>}
                {result.details?.map((diff) => <DifferenceDetails key={diff.area} history diff={diff} />)}
              </div>
            ))}
            {entry.details?.map((diff) => <DifferenceDetails key={diff.area} history diff={diff} />)}
          </section>
        );
      })}
      {!!data && data.entries.length > limit && (
        <Button onClick={() => setLimit((n) => n + 20)}>{t('pages.index.changes.more', { remaining: data.entries.length - limit })}</Button>
      )}
    </div>
  );
}
