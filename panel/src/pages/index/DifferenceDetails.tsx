import dayjs from 'dayjs';
import { useTranslation } from 'react-i18next';

type FieldChange = { field: string; from?: string; to?: string };
export type RowChange = { kind: 'added' | 'changed' | 'removed'; name: string; fields?: FieldChange[] };
export type Difference = { area: string; added: number; changed: number; removed: number; rows?: RowChange[] };

export function ChangeFields({ area, row }: { area: string; row: RowChange }) {
  const { t } = useTranslation();
  const format = (key: string, value?: string) => {
    if (!value) return '—';
    if (value === 'true' || value === 'false') return t('pages.index.changes.' + value);
    if (key === 'expiryAt') return value === '0' ? t('pages.index.changes.never') : dayjs(Number(value)).format('DD.MM.YYYY HH:mm');
    if (key === 'allowExit' && area === 'clients') return t('pages.index.changes.exit' + value);
    if (key === 'groupId' && value === '0') return t('none');
    return value;
  };
  return row.fields?.map(({ field, from, to }) => (
    <span className="backup-field" key={field}>
      {t('pages.index.fields.' + field, { defaultValue: field })}
      {row.kind !== 'changed' ? <bdi> · {format(field, to)}</bdi> :
        from !== to && <span> · <bdi>{format(field, from)}</bdi> → <bdi>{format(field, to)}</bdi></span>}
    </span>
  ));
}

export function DifferenceDetails({ diff, history }: { diff: Difference; history?: boolean }) {
  const { t } = useTranslation();
  const label = t('pages.index.areas.' + diff.area) + ' · ' + t(history ? 'pages.index.previousDelta' : 'pages.index.delta', {
    added: diff.added, changed: diff.changed, removed: diff.removed,
  });
  if (!diff.rows?.length) return <p>{label}</p>;
  const remaining = diff.added + diff.changed + diff.removed - diff.rows.length;
  return (
    <details className="backup-diff">
      <summary>{label}</summary>
      {diff.rows.map((row, i) => (
        <div key={i}>
          <strong>{t('pages.index.changes.' + row.kind)}{row.name && ' · ' + row.name}</strong>
          <ChangeFields area={diff.area} row={row} />
        </div>
      ))}
      {remaining > 0 && <p>{t('pages.index.changes.more', { remaining })}</p>}
    </details>
  );
}
