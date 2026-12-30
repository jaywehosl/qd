import { useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';

import { Button, Dialog, Divider, Field, Input, Switch, Tag } from '@/components/ds';
import { VerticalTabs } from '@/components/ui';
import { useCompactAdmin } from '@/hooks/useMediaQuery';
import { AdminSearch } from '@/components/ui/AdminSearch';
import { faultDetail } from '@/lib/notice';
import { getMessage } from '@/utils/messageBus';
import { HttpUtil } from '@/utils';
import { useFormSeed } from '@/hooks/useFormSeed';
import type { ClientRecord, Entrypoint, GroupSummary } from '@/schemas/client';
interface GroupEditModalProps {
  open: boolean;
  group: GroupSummary | null;
  groups: GroupSummary[];
  entrypoints: Entrypoint[];
  clients: ClientRecord[];
  loading: boolean;
  loadError?: string;
  retry: () => void;
  onClose: () => void;
  onSaved: () => void;
}

export default function GroupEditModal({
  open,
  group,
  groups,
  entrypoints,
  clients,
  loading,
  loadError,
  retry,
  onClose,
  onSaved,
}: GroupEditModalProps) {
  const { t } = useTranslation();
  const message = getMessage();

  const [tag, setTag] = useState('');
  const [entrypointIds, setEntrypointIds] = useState<number[]>([]);
  const [members, setMembers] = useState<number[]>([]);
  const [deviceLimit, setDeviceLimit] = useState(0);
  const [allowExit, setAllowExit] = useState(false);
  const [allowDev, setAllowDev] = useState(false);
  const [allowCore, setAllowCore] = useState(false);
  const [saving, setSaving] = useState(false);
  const [touched, setTouched] = useState(false);
  const [tab, setTab] = useState('general');
  const [search, setSearch] = useState('');
  const [selectedOnly, setSelectedOnly] = useState(false);

  const activeEntrypoints = useMemo(() => entrypoints.filter((e) => e.enable !== false), [entrypoints]);
  const originalMembers = useMemo(
    () => clients.filter((c) => c.group === group?.tag).map((c) => c.id),
    [clients, group?.tag],
  );

  useFormSeed(open, group?.uid || group?.tag || '', () => {
    if (!group) return;
    setTab('general');
    setSearch('');
    setSelectedOnly(false);
    setTag(group.tag);
    setEntrypointIds([...(group.entrypointIds ?? [])]);
    setMembers(originalMembers);
    setDeviceLimit(group.deviceLimit || 0);
    setAllowExit(!!group.allowExit);
    setAllowDev(!!group.allowDev);
    setAllowCore(!!group.allowCore);
    setTouched(false);
  });

  useEffect(() => {
    if (!open || touched) return;
    setMembers(originalMembers);
  }, [open, touched, originalMembers]);

  function toggleEntry(id: number) {
    setEntrypointIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  }

  function toggleClient(id: number) {
    setTouched(true);
    setMembers((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  }

  const stale = !group?.uid || !group.editBase ||
    !groups.some((g) => g.id === group.id && g.uid === group.uid && g.editBase === group.editBase) ||
    clients.some((c) => c.editBase !== group.editBase) || entrypoints.some((e) => e.editBase !== group.editBase);
  const unavailable = loading || !!loadError || stale;
  const chosen = useMemo(() => new Set(members), [members]);
  const before = useMemo(() => new Set(originalMembers), [originalMembers]);
  const added = members.filter((id) => !before.has(id));
  const removed = originalMembers.filter((id) => !chosen.has(id));
  const needle = search.trim().toLowerCase();
  const visible = clients.filter((c) => (!selectedOnly || chosen.has(c.id)) &&
    (!needle || [c.tag, c.comment, c.group].some((text) => text?.toLowerCase().includes(needle))));

  async function submit() {
    if (!group || saving || unavailable) return;
    const nextTag = tag.trim();
    if (!nextTag) {
      message.error(t('pages.groups.nameRequired', { defaultValue: 'Group tag cannot be empty' }));
      return;
    }
    if (groups.some((g) => g.id !== group.id && g.tag.toLowerCase() === nextTag.toLowerCase())) {
      message.error(t('pages.groups.renameCollision', { name: nextTag }));
      return;
    }

    setSaving(true);
    try {
      const msg = await HttpUtil.post('/panel/api/clients/groups/save', {
        id: group.id, tag: nextTag, entrypointIds, deviceLimit, allowExit, allowDev, allowCore,
        addMembers: added, removeMembers: removed,
        uid: group.uid, editBase: group.editBase,
      }, { silent: true });
      if (!msg?.success) { if (msg?.msg) message.error(msg.msg); return; }

      message.success(t('pages.groups.saveSuccess', { defaultValue: 'Group saved' }));
      onSaved();
      onClose();
    } finally {
      setSaving(false);
    }
  }

  const onPhone = useCompactAdmin();
  const shows = (part: string) => !onPhone || tab === part;

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => { if (!o && !saving) onClose(); }}
      width={720}
      autoHeight
      confirmLoading={saving}
      title={onPhone ? (
        <span className="ms-title">
          <small>{t('pages.groups.editGroup', { defaultValue: 'Edit Group' })}</small>
          <span>{group?.tag ?? '—'}</span>
        </span>
      ) : (
        <span className="ef-title">
          {t('edit', { defaultValue: 'Edit' })}
          <Tag tone="success" className="ef-title__node">{group?.tag ?? '—'}</Tag>
          {t('pages.groups.groupWord', { defaultValue: 'group' })}
        </span>
      )}
      footer={(
        <div className={onPhone ? 'ms-actions' : 'ge-actions'}>
          <Button disabled={saving} onClick={onClose}>{t('close')}</Button>
          <Button variant="primary" disabled={unavailable} loading={saving} onClick={submit}>{t('save')}</Button>
        </div>
      )}
    >
      <div className="group-edit">
      {loadError ? (
        <div className="ms-error" role="alert">
          <span>{loadError}</span>
          <Button onClick={retry}>{t('refresh')}</Button>
        </div>
      ) : loading ? (
        <p role="status">{t('loading')}</p>
      ) : stale ? (
        <p className="ms-error" role="alert">{faultDetail('A106', t, t('editConflict'))}</p>
      ) : null}
      {onPhone && (
        <div className="ge-tabs">
          <VerticalTabs
            items={[
              { key: 'general', label: t('pages.groups.tabGeneral', { defaultValue: 'General' }) },
              { key: 'members', label: t('pages.groups.tabMembers', { defaultValue: 'Members' }) },
            ]}
            activeKey={tab}
            onChange={setTab}
          />
        </div>
      )}
      {shows('general') && (
      <>
      <div className="ge-head">
        <Field label={t('pages.groups.groupTag', { defaultValue: 'Group Tag' })}>
          <Input value={tag} onChange={(e) => setTag(e.target.value)} />
        </Field>
        <Field label={t('pages.groups.deviceLimit', { defaultValue: 'Device limit' })}>
          <Input
            type="number"
            min={0}
            value={deviceLimit}
            onChange={(e) => setDeviceLimit(Math.max(0, Number(e.target.value) || 0))}
          />
        </Field>
      </div>

      <div className="ge-toggles">
        <div className="ge-toggle">
          <span className="ge-toggle__label">
            {t('pages.groups.allowExit', { defaultValue: 'Allow exit nodes' })}
          </span>
          <Switch
            checked={allowExit}
            onChange={setAllowExit}
            aria-label={t('pages.groups.allowExit', { defaultValue: 'Allow exit nodes' })}
          />
        </div>
        <div className="ge-toggle">
          <span className="ge-toggle__label">{t('pages.groups.allowDev')}</span>
          <Switch checked={allowDev} onChange={setAllowDev} aria-label={t('pages.groups.allowDev')} />
        </div>
        <div className="ge-toggle">
          <span className="ge-toggle__label">{t('pages.groups.allowCore')}</span>
          <Switch checked={allowCore} onChange={setAllowCore} aria-label={t('pages.groups.allowCore')} />
        </div>
      </div>
      </>
      )}

      {shows('members') && !unavailable && (
      <>
      <Divider>{t('pages.groups.inboundsInGroup', { defaultValue: 'Entrypoints in group' })}</Divider>
      {activeEntrypoints.length === 0 ? (
        <div className="ge-empty">{t('pages.groups.noInbounds', { defaultValue: 'No active entrypoints.' })}</div>
      ) : (
        <div className="ge-picks">
          {activeEntrypoints.map((e) => {
            const on = entrypointIds.includes(e.id);
            return (
              <button
                type="button"
                key={e.uid || e.id}
                aria-pressed={on}
                className="ge-pick"
                disabled={saving}
                onClick={() => toggleEntry(e.id)}
              >
                {e.tag?.trim() || String(e.id)}
              </button>
            );
          })}
        </div>
      )}

      <Divider>{t('pages.groups.clientsInGroup', { defaultValue: 'Clients in group' })}</Divider>
      {clients.length > 0 && (
        <div className="ge-filter">
          <AdminSearch label={t('pages.clients.searchPlaceholder')} value={search} onChange={setSearch} />
          <button type="button" className="ge-pick" aria-pressed={selectedOnly} onClick={() => setSelectedOnly(!selectedOnly)}>
            {t('pages.index.merge.selected', { count: chosen.size })}
          </button>
          {(added.length > 0 || removed.length > 0) && (
            <span className="ge-delta" role="status">+{added.length} · −{removed.length}</span>
          )}
        </div>
      )}
      {!clients.length ? (
        <div className="ge-empty">{t('pages.groups.noClients', { defaultValue: 'No clients yet.' })}</div>
      ) : !visible.length ? (
        <div className="ge-empty">{t('noData')}</div>
      ) : (
        <div className="ge-picks">
          {visible.map((c) => {
            const on = chosen.has(c.id);
            const taken = !!c.group && c.group !== group?.tag;
            return (
              <button
                type="button"
                key={c.uid || c.id}
                className="ge-pick"
                aria-pressed={on}
                disabled={saving}
                onClick={() => toggleClient(c.id)}
              >
                {c.tag}
                {taken && <small>{t('pages.groups.movesFrom', { name: c.group })}</small>}
              </button>
            );
          })}
        </div>
      )}
      </>
      )}
      </div>
    </Dialog>
  );
}
