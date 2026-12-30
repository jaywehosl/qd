import i18next from 'i18next';
import { LeftOutlined, RightOutlined } from '@ant-design/icons';
import { Select } from './Select';
import { useState } from 'react';

export interface PaginationProps {
  page: number;
  pageSize: number;
  total: number;
  onChange: (page: number, pageSize: number) => void;
  pageSizeOptions?: number[];
  compact?: boolean;
  showTotal?: (total: number, range: [number, number]) => string;
}

function pageList(current: number, totalPages: number): (number | 'gap')[] {
  if (totalPages <= 7) return Array.from({ length: totalPages }, (_, i) => i + 1);
  const out: (number | 'gap')[] = [1];
  const start = Math.max(2, current - 1);
  const end = Math.min(totalPages - 1, current + 1);
  if (start > 2) out.push('gap');
  for (let p = start; p <= end; p++) out.push(p);
  if (end < totalPages - 1) out.push('gap');
  out.push(totalPages);
  return out;
}

export function Pagination({
  page,
  pageSize,
  total,
  onChange,
  pageSizeOptions = [10, 25, 50, 100],
  showTotal,
  compact = false,
}: PaginationProps) {
  const [draft, setDraft] = useState<string | null>(null);
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const current = Math.min(Math.max(1, page), totalPages);
  const from = total === 0 ? 0 : (current - 1) * pageSize + 1;
  const to = Math.min(current * pageSize, total);

  function go(p: number) {
    setDraft(null);
    const next = Math.min(Math.max(1, p), totalPages);
    if (next !== current) onChange(next, pageSize);
  }

  return (
    <div className={compact ? 'ds-pagination is-compact' : 'ds-pagination'}>
      {showTotal && (
        <span className="ds-pagination__total">{showTotal(total, [from, to])}</span>
      )}

      <div className="ds-pagination__pages">
        <button className="ds-pager__btn" disabled={current <= 1} onClick={() => go(current - 1)} aria-label={i18next.t('aria.previous')}>
          <LeftOutlined />
        </button>
        {compact ? (
          <span className="ds-pager__position">
            <input
              type="text"
              inputMode="numeric"
              enterKeyHint="go"
              aria-label={i18next.t('adminSearch.page')}
              value={draft ?? String(current)}
              disabled={totalPages === 1}
              onFocus={(e) => e.currentTarget.select()}
              onChange={(e) => setDraft(e.target.value.replace(/\D/g, '').slice(0, String(totalPages).length))}
              onBlur={() => setDraft(null)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && draft) go(Number(draft));
                if (e.key === 'Escape' || e.key === 'Enter') e.currentTarget.blur();
              }}
            />
            <span>/ {totalPages}</span>
          </span>
        ) : pageList(current, totalPages).map((p, i) =>
          p === 'gap' ? (
            <span key={`gap-${i}`} className="ds-pager__gap">…</span>
          ) : (
            <button
              key={p}
              aria-current={p === current ? 'page' : undefined}
              className={`ds-pager__btn${p === current ? ' is-active' : ''}`}
              onClick={() => go(p)}
            >
              {p}
            </button>
          ),
        )}
        <button className="ds-pager__btn" disabled={current >= totalPages} onClick={() => go(current + 1)} aria-label={i18next.t('aria.next')}>
          <RightOutlined />
        </button>
      </div>

      <div className="ds-pagination__size">
        <Select
          value={String(pageSize)}
          onChange={(v) => onChange(1, Number(v))}
          options={Array.from(new Set([...pageSizeOptions, pageSize])).sort((a, b) => a - b).map((n) => ({
            value: String(n), label: i18next.t('aria.perPage', { n }),
          }))}
        />
      </div>
    </div>
  );
}
