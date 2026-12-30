import { useEffect, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';

import { holdSocket } from '@/api/websocket';
import { keys } from '@/api/queryKeys';

type Handler = (payload: unknown) => void;

export function useWebSocketBridge() {
  const queryClient = useQueryClient();
  const [revoked, setRevoked] = useState(false);

  useEffect(() => {
    const refresh = () => {
      queryClient.invalidateQueries({ queryKey: keys.clients.root() });
      queryClient.invalidateQueries({ queryKey: keys.entrypoints() });
      queryClient.invalidateQueries({ queryKey: keys.settings.root() });
      queryClient.invalidateQueries({ queryKey: ['dns', 'records'] });
      queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
    };
    let configuration: string | undefined;
    const onConfiguration: Handler = (payload) => {
      if (typeof payload !== 'string' || payload === configuration) return;
      configuration = payload;
      refresh();
    };

    const onNodes: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      queryClient.setQueryData(keys.nodes.list(), payload);
    };

    const disconnected: Handler = (code) => {
      if (code !== 1008) return;
      setRevoked(true);
      queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== 'client' });
      void queryClient.invalidateQueries({ queryKey: ['client', 'state'] });
    };
    const release = holdSocket({ configuration: onConfiguration, nodes: onNodes, disconnected });
    window.addEventListener('qd-edit-conflict', refresh);
    return () => {
      window.removeEventListener('qd-edit-conflict', refresh);
      release();
    };
  }, [queryClient]);
  return revoked;
}
