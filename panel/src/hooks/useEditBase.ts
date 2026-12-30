import { useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { keys } from '@/api/queryKeys';
import type { NodeRecord } from '@/schemas/node';

export function useEditBase(open: boolean) {
  const client = useQueryClient();
  const base = useRef('');
  useEffect(() => {
    base.current = '';
    if (!open) return;
    const capture = () => {
      if (base.current) return;
      const nodes = client.getQueryData<NodeRecord[]>(keys.nodes.list());
      const node = nodes?.find((n) => n.online && n.digest && !n.mismatch && !n.pendingUntil);
      if (node) base.current = String(node.revision) + '.' + node.digest;
    };
    capture();
    if (!base.current) return client.getQueryCache().subscribe(capture);
  }, [open, client]);
  return () => base.current;
}
