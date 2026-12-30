import { useCallback, useMemo, useRef } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { HttpUtil, Msg } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { keys } from '@/api/queryKeys';
import { useAllSettings } from '@/api/queries/useAllSettings';
import {
  ClientPageResponseSchema,
  ClientRecordListSchema,
  EntrypointListSchema,
  OnlinesSchema,
  type ClientDevice,
  type ClientAddress,
  type ClientRecord,
  type ClientTraffic,
  type ClientsSummary,
  type ClientPageResponse,
  type Entrypoint,
} from '@/schemas/client';

export type { ClientRecord, ClientTraffic, ClientDevice, ClientAddress, ClientsSummary, Entrypoint };

export type ClientStatus = '' | 'online' | 'active' | 'expiring' | 'expired' | 'disabled';

export interface ClientQueryParams {
  page: number;
  pageSize: number;
  search?: string;
  group?: string;
  status?: ClientStatus;
  sort?: string;
  order?: 'ascend' | 'descend';
}

const DEFAULT_SUMMARY: ClientsSummary = {
  total: 0, active: 0, online: [], expired: [], expiring: [], disabled: [],
};

type ClientStatRow = ClientTraffic & { uid?: string };

async function fetchClientPage(params: ClientQueryParams): Promise<ClientPageResponse> {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') query.set(key, String(value));
  }
  const msg = await HttpUtil.get(`/panel/api/clients/list/paged?${query}`, undefined, { silent: true });
  if (!msg?.success || !msg.obj) throw new Error(msg?.msg || 'Failed to fetch clients');
  const validated = parseMsg(msg, ClientPageResponseSchema, 'clients/list/paged');
  if (!validated.obj) throw new Error('Empty clients response');
  return validated.obj;
}

export async function fetchEntrypoints(): Promise<Entrypoint[]> {
  const msg = await HttpUtil.get('/panel/api/entrypoints', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch entrypoints');
  return parseMsg(msg, EntrypointListSchema, 'entrypoints').obj ?? [];
}

export function useEntrypoints() {
  return useQuery({ queryKey: keys.entrypoints(), queryFn: fetchEntrypoints, staleTime: Infinity });
}

export function useAllClients(open: boolean) {
  return useQuery<ClientRecord[]>({
    queryKey: keys.clients.all(),
    queryFn: async ({ signal }) => {
      const msg = await HttpUtil.get('/panel/api/clients/list', undefined, { silent: true, signal });
      if (!msg?.success || !Array.isArray(msg.obj)) throw new Error(msg?.msg || 'Failed to load clients');
      return parseMsg(msg, ClientRecordListSchema, 'clients/list').obj ?? [];
    },
    enabled: open,
    staleTime: 0,
  });
}

export function useClients(params: ClientQueryParams) {
  const queryClient = useQueryClient();
  const { allSetting } = useAllSettings();
  const pageSize = params.pageSize || (Number(allSetting.pageSize) > 0 ? Number(allSetting.pageSize) : 200);
  const query = { ...params, pageSize };

  const listQuery = useQuery({
    queryKey: keys.clients.list(query),
    queryFn: () => fetchClientPage(query),
    staleTime: Infinity,
    placeholderData: keepPreviousData,
  });

  const onlinesQuery = useQuery({
    queryKey: keys.clients.onlines(),
    queryFn: async () => {
      const msg = await HttpUtil.get('/panel/api/clients/onlines', undefined, { silent: true });
      if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch onlines');
      return parseMsg(msg, OnlinesSchema, 'clients/onlines').obj ?? [];
    },
    staleTime: Infinity,
  });

  const summary = useMemo<ClientsSummary>(() => {
    const served = listQuery.data?.summary ?? DEFAULT_SUMMARY;
    return onlinesQuery.data ? { ...served, online: onlinesQuery.data } : served;
  }, [listQuery.data?.summary, onlinesQuery.data]);

  const invalidateAll = useCallback(() => {
    return queryClient.invalidateQueries({ queryKey: keys.clients.root() });
  }, [queryClient]);

  const afterWrite = { onSuccess: (msg: Msg<unknown> | null) => { if (msg?.success) invalidateAll(); } };

  const { mutateAsync: create } = useMutation({
    mutationFn: (client: Record<string, unknown>) => HttpUtil.post('/panel/api/clients/add', client),
    ...afterWrite,
  });
  const { mutateAsync: save } = useMutation({
    mutationFn: ({ id, client }: { id: number; client: Record<string, unknown> }) =>
      HttpUtil.post(`/panel/api/clients/update/${id}`, client),
    ...afterWrite,
  });
  const { mutateAsync: remove } = useMutation({
    mutationFn: ({ id, uid, editBase }: ClientRecord) => HttpUtil.post(`/panel/api/clients/del/${id}`, { uid, editBase }),
    ...afterWrite,
  });
  const { mutateAsync: resetTraffic } = useMutation({
    mutationFn: ({ id, uid, editBase }: ClientRecord) => HttpUtil.post(`/panel/api/clients/resetTraffic/${id}`, { uid, editBase }),
    ...afterWrite,
  });

  const update = useCallback(
    (id: number, client: Record<string, unknown>) => save({ id, client }),
    [save],
  );
  const setEnable = useCallback(({ id, uid, editBase }: ClientRecord, enable: boolean) => update(id, { enable, uid, editBase }), [update]);

  const queryRef = useRef(query);
  queryRef.current = query;

  const applyTrafficEvent = useCallback((payload: unknown) => {
    const online = (payload as { onlineClients?: string[] } | null)?.onlineClients;
    if (!Array.isArray(online)) return;
    const previous = queryClient.getQueryData<string[]>(keys.clients.onlines());
    const tags = new Set(online);
    if (previous && previous.length === tags.size && previous.every((tag) => tags.has(tag))) return;
    queryClient.setQueryData(keys.clients.onlines(), online);
    void queryClient.invalidateQueries({ queryKey: keys.clients.list({ status: 'online' }) });
  }, [queryClient]);

  const applyClientStatsEvent = useCallback((payload: unknown) => {
    const { clients: rows, sessionsKnown } = (payload ?? {}) as { clients?: ClientStatRow[]; sessionsKnown?: boolean };
    if (!Array.isArray(rows)) return;
    const byUid = new Map<string, ClientStatRow>();
    for (const row of rows) if (row?.uid) byUid.set(row.uid, row);
    queryClient.setQueryData<ClientPageResponse>(keys.clients.list(queryRef.current), (prev) => {
      if (!prev) return prev;
      const summary = prev.summary && typeof sessionsKnown === 'boolean' && prev.summary.sessionsKnown !== sessionsKnown
        ? { ...prev.summary, sessionsKnown } : prev.summary;
      let touched = summary !== prev.summary;
      const items = prev.items.map((row) => {
        const fresh = row.uid && byUid.get(row.uid);
        if (!fresh) return row;
        touched = true;
        return {
          ...row,
          traffic: fresh.up === undefined && fresh.down === undefined
            ? null : { up: fresh.up, down: fresh.down, lastOnline: fresh.lastOnline },
        };
      });
      return touched ? { ...prev, summary, items } : prev;
    });
  }, [queryClient]);

  return {
    clients: listQuery.data?.items ?? [],
    total: listQuery.data?.total ?? 0,
    filtered: listQuery.data?.filtered ?? 0,
    summary,
    allGroups: listQuery.data?.groups ?? [],
    editBase: listQuery.data?.editBase,
    onlines: summary.online,
    loading: listQuery.isPending || listQuery.isPlaceholderData,
    refreshing: listQuery.isFetching,
    fetched: listQuery.data !== undefined || listQuery.isError,
    fetchError: listQuery.error ? (listQuery.error as Error).message : '',
    expireDiff: (Number(allSetting.expireDiff) > 0 ? Number(allSetting.expireDiff) : 3) * 86400000,
    pageSize,
    refresh: invalidateAll,
    create,
    update,
    remove,
    resetTraffic,
    setEnable,
    applyTrafficEvent,
    applyClientStatsEvent,
  };
}
