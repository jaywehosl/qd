import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Input } from '@/components/ds';
import { ChangeFields, type RowChange } from './DifferenceDetails';

type Option = RowChange & { area: string; blocks?: number };
export type MergeOptions = { merge: string; options: Option[] | null; local: number; source: number };

type Props = {
  source: string;
  comparison: MergeOptions;
  selected: number[];
  disabled: boolean;
  onChange: (selection: number[]) => void;
};

const batch = 40;

export default function MergePicker({ source, comparison, selected, disabled, onChange }: Props) {
  const { t } = useTranslation();
  const [query, setQuery] = useState('');
  const [limit, setLimit] = useState(batch);
  const [onlySelected, setOnlySelected] = useState(false);
  const chosen = new Set(selected);
  const search = query.trim().toLowerCase();
  const options = comparison.options ?? [];
  const matches = options.map((row, i) => ({ row, i })).filter(({ row, i }) => {
    if (onlySelected && !chosen.has(i)) return false;
    if (!search) return true;
    const words = [row.name, t('pages.index.areas.' + row.area), t('pages.index.changes.' + row.kind)];
    for (const f of row.fields ?? []) words.push(t('pages.index.fields.' + f.field), f.from ?? '', f.to ?? '');
    return words.join(' ').toLowerCase().includes(search);
  });

  function toggle(index: number) {
    onChange(chosen.has(index) ? selected.filter((n) => n !== index) : [...selected, index].sort((a, b) => a - b));
  }

  return (
    <>
      <div className="backup-meta">
        <strong>{source}</strong>
        <p>{t('pages.index.merge.hint', { local: comparison.local, source: comparison.source })}</p>
      </div>
      {options.length > 0 && (
        <div className="merge-filter">
          <Input type="search" value={query} placeholder={t('pages.index.merge.search')} aria-label={t('pages.index.merge.search')}
            onChange={(e) => { setQuery(e.target.value); setLimit(batch); }} />
          <Button variant="text" aria-pressed={onlySelected} disabled={disabled || (!selected.length && !onlySelected)}
            onClick={() => { setOnlySelected(!onlySelected); setLimit(batch); }}>
            {t(onlySelected ? 'pages.index.merge.all' : 'pages.index.merge.selected', { count: selected.length })}
          </Button>
        </div>
      )}
      {!matches.length && <p>{t(options.length ? 'pages.index.merge.noMatches' : 'pages.index.merge.none')}</p>}
      {matches.slice(0, limit).map(({ row, i }, index) => (
        <div className="merge-option" key={i}>
          {(index === 0 || matches[index - 1].row.area !== row.area) && (
            <strong className="merge-area">{t('pages.index.areas.' + row.area)}</strong>
          )}
          <label className={chosen.has(i) ? 'is-selected' : undefined}>
            <input type="checkbox" className="ds-check" checked={chosen.has(i)} disabled={disabled} onChange={() => toggle(i)} />
            <span className="backup-detail">
              {row.kind !== 'changed' && <strong className={'merge-' + row.kind}>{t('pages.index.changes.' + row.kind)} · </strong>}
              {row.name && <bdi>{row.name}</bdi>}
              <ChangeFields area={row.area} row={row} />
              {!!row.blocks && <span className="backup-field">{t('pages.index.merge.blocks', { count: row.blocks })}</span>}
            </span>
          </label>
        </div>
      ))}
      {matches.length > limit && (
        <Button onClick={() => setLimit(limit + batch)}>{t('pages.index.merge.more', { count: matches.length - limit })}</Button>
      )}
    </>
  );
}
