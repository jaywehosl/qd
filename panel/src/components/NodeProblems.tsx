import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ds';

export default function NodeProblems({ items }: { items: { name: string; reason: string }[] }) {
  const { t } = useTranslation();
  const [expanded, setExpanded] = useState(false);
  const groups = new Map<string, string[]>();
  const extra = items.length - 3;
  for (const { name, reason } of expanded ? items : items.slice(0, 3)) {
    const names = groups.get(reason) ?? [];
    names.push(name);
    groups.set(reason, names);
  }

  return (
    <>
      <div className="backup-detail node-problems">
        {Array.from(groups, ([reason, names]) => (
          <p key={reason}><bdi>{names.join(', ')}</bdi>{reason && <> · {reason}</>}</p>
        ))}
      </div>
      {extra > 0 && (
        <Button size="sm" variant="text" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
          {expanded ? t('adminSearch.less') : t('adminSearch.more', { n: extra })}
        </Button>
      )}
    </>
  );
}
