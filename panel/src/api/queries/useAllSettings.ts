import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';

import { HttpUtil } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { AllSetting } from '@/models/setting';
import { AllSettingSchema, type AllSettingInput } from '@/schemas/setting';
import { keys } from '@/api/queryKeys';

type Field = keyof Omit<AllSetting, 'equals'>;
type Value = AllSetting[Field];
type Changes = Partial<Record<Field, { before: Value; next: Value }>>;
type Outcome = { applied?: boolean; applyError?: string };

const fields = Object.keys(new AllSetting()) as Field[];

async function fetchAllSetting(): Promise<AllSettingInput | null> {
  const msg = await HttpUtil.post('/panel/setting/all', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch settings');
  return parseMsg(msg, AllSettingSchema, 'setting/all').obj;
}

export function useAllSettings() {
  const queryClient = useQueryClient();
  const [changes, setChanges] = useState<Changes>({});
  const [spinning, setSpinning] = useState(false);
  const [paused, setPaused] = useState(false);
  const [unconfirmed, setUnconfirmed] = useState('');
  const sending = useRef(false);
  const query = useQuery({
    queryKey: keys.settings.all(),
    queryFn: fetchAllSetting,
    staleTime: Infinity,
  });
  const server = useMemo(() => new AllSetting(query.data), [query.data]);
  const available = query.data?.networkAvailable === true;
  const draft = useMemo(() => {
    const next = new AllSetting(server);
    for (const key of fields) {
      const edit = changes[key];
      if (edit) Object.assign(next, { [key]: edit.next });
    }
    return next;
  }, [changes, server]);

  const conflicts = useMemo(() => fields.flatMap((field) => {
    const edit = changes[field];
    if (!edit || spinning || !available || edit.before === server[field] || edit.next === server[field]) return [];
    return [{ field, current: server[field], ...edit }];
  }), [changes, server, available, spinning]);

  useEffect(() => {
    if (spinning || !available) return;
    setChanges((prev) => {
      const done = fields.filter((key) => prev[key]?.next === server[key]);
      if (!done.length) return prev;
      const next = { ...prev };
      for (const key of done) delete next[key];
      return next;
    });
  }, [server, spinning, available]);

  const updateSetting = useCallback((patch: Partial<AllSetting>) => {
    setPaused(false);
    setChanges((prev) => {
      const next = { ...prev };
      for (const key of fields) {
        const value = patch[key];
        if (value === undefined) continue;
        if (!spinning && value === server[key]) delete next[key];
        else next[key] = { before: prev[key]?.before ?? server[key], next: value };
      }
      return next;
    });
  }, [server, spinning]);

  const resolveConflict = useCallback((keepMine: boolean) => {
    setChanges((prev) => {
      const next = { ...prev };
      for (const change of conflicts) {
        if (keepMine) next[change.field] = { before: change.current, next: change.next };
        else delete next[change.field];
      }
      return next;
    });
    setPaused(false);
  }, [conflicts]);

  const discard = useCallback(() => {
    setChanges({});
    setPaused(false);
  }, []);

  const saveAll = useCallback(async () => {
    if (sending.current || conflicts.length || !query.data) return;
    const patch: Partial<Record<Field, Value>> = {};
    const expected: Partial<Record<Field, Value>> = {};
    for (const key of fields) {
      const edit = changes[key];
      if (!edit || edit.next === server[key]) continue;
      if (!available && key !== 'pageSize' && key !== 'expireDiff') return;
      patch[key] = edit.next;
      expected[key] = edit.before;
    }
    if (!Object.keys(patch).length) return;
    sending.current = true;
    setSpinning(true);
    try {
      const result = await HttpUtil.post<Outcome>('/panel/setting/update', { ...patch, expected });
      if (result?.success && result.obj?.applied !== undefined) {
        setUnconfirmed(result.obj.applied ? '' : result.obj.applyError || '—');
      }
      await queryClient.invalidateQueries({ queryKey: keys.settings.all() });
      setPaused(!result?.success);
      if (result?.success) {
        setChanges((prev) => {
          const next = { ...prev };
          for (const field of fields) {
            const sent = changes[field];
            const latest = prev[field];
            if (!sent || !latest) continue;
            if (sent === latest) delete next[field];
            else next[field] = { before: sent.next, next: latest.next };
          }
          return next;
        });
      }
    } catch {
      setPaused(true);
    } finally {
      sending.current = false;
      setSpinning(false);
    }
  }, [available, changes, conflicts.length, query.data, queryClient, server]);

  return {
    allSetting: draft,
    originalSetting: server,
    updateSetting,
    fetched: query.data !== undefined || query.isError,
    available, spinning, conflicts, paused, unconfirmed,
    resolveConflict, discard, saveAll,
    saveDisabled: server.equals(draft),
    refreshSettings: query.refetch,
    dismissWarning: () => setUnconfirmed(''),
  };
}
