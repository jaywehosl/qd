import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Dialog } from '@/components/ds';

type Request = { missing: string[]; resolve: (accepted: boolean) => void };

export default function PartialWrite() {
  const { t } = useTranslation();
  const [request, setRequest] = useState<Request | null>(null);
  useEffect(() => {
    let active: Request | null = null;
    const show = (event: Event) => {
      const next = (event as CustomEvent<Request>).detail;
      if (active) return next.resolve(false);
      active = next;
      setRequest({
        missing: next.missing,
        resolve: (ok) => {
          active = null;
          setRequest(null);
          next.resolve(ok);
        },
      });
    };
    window.addEventListener('qd-partial-write', show);
    return () => {
      window.removeEventListener('qd-partial-write', show);
      active?.resolve(false);
    };
  }, []);

  return (
    <Dialog
      open={!!request}
      title={t('pages.nodes.partialTitle')}
      onOpenChange={(open) => { if (!open) request?.resolve(false); }}
      okDanger
      onOk={() => request?.resolve(true)}
      okText={t('pages.nodes.partialAccept')}
      cancelText={t('cancel')}
    >
      <div className="backup-list">
        <p>{t('pages.nodes.partialWarning')}</p>
        {request?.missing.map((name) => <p key={name} className="backup-detail">{name}</p>)}
      </div>
    </Dialog>
  );
}
