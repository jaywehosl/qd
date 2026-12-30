import { useEffect, useRef, useState } from 'react';
import { HttpUtil } from '@/utils';
import type { ClientRecord } from '@/hooks/useClients';

type Subject = Pick<ClientRecord, 'id' | 'uid' | 'editBase'>;

export function useClientAction(open: boolean, scope: string, onChanged: () => void) {
  const [request, setRequest] = useState<{ scope: string; key: string; until: number }>();
  const [busy, setBusy] = useState('');
  const pending = useRef(false);
  const asking = open && request?.scope === scope ? request.key : undefined;
  useEffect(() => {
    if (!request) return;
    if (!open || scope !== request.scope) {
      setRequest(undefined);
      return;
    }
    const timer = window.setTimeout(() => setRequest(undefined), Math.max(0, request.until - Date.now()));
    return () => window.clearTimeout(timer);
  }, [open, request, scope]);

  async function confirm(key: string, client: Subject | null, action: string, fields: Record<string, unknown>) {
    if (!open || pending.current || !client) return;
    if (asking !== key || !request || Date.now() >= request.until) {
      setRequest({ scope, key, until: Date.now() + 4000 });
      return;
    }
    setRequest(undefined);
    pending.current = true;
    setBusy(key);
    try {
      await HttpUtil.post('/panel/api/clients/' + action, {
        clientId: client.id, uid: client.uid, editBase: client.editBase, ...fields,
      });
      await onChanged();
    } finally {
      pending.current = false;
      setBusy('');
    }
  }

  return { asking, busy, confirm };
}
