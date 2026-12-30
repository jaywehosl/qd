import { lazy, useCallback, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  DeleteOutlined,
  EditOutlined,
  InboxOutlined,
  PlusOutlined,
  TagsOutlined,
  TeamOutlined,
} from '@ant-design/icons';

import {
  Button,
  Card,
  DataTable,
  Dialog,
  Field,
  Input,
  Stat,
  Tag,
  Tooltip,
  TooltipProvider,
  type ColumnDef,
} from '@/components/ds';
import { useTheme } from '@/hooks/useTheme';
import { usePageTitle } from '@/hooks/usePageTitle';
import { useAllClients, useEntrypoints } from '@/hooks/useClients';
import { HttpUtil } from '@/utils';
import { keys } from '@/api/queryKeys';
import { getMessage } from '@/utils/messageBus';
import { LazyMount } from '@/components/utility';
import {
  GroupSummaryListSchema,
  type GroupSummary,
} from '@/schemas/client';
import { parseMsg } from '@/utils/zodValidate';
import { phone } from '@/lib/phone';
import { useCompactAdmin } from '@/hooks/useMediaQuery';
import { AdminSearch } from '@/components/ui/AdminSearch';
import { useEditBase } from '@/hooks/useEditBase';
import { faultDetail } from '@/lib/notice';

const GroupEditModal = lazy(() => import('./GroupEditModal'));

async function fetchGroups(): Promise<GroupSummary[]> {
  const msg = await HttpUtil.get('/panel/api/clients/groups', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to load groups');
  return parseMsg(msg, GroupSummaryListSchema, 'clients/groups').obj ?? [];
}

interface ConfirmState {
  group: GroupSummary;
  title: string;
  content: string;
  okText: string;
  onOk: () => void | Promise<void>;
}

export default function GroupsPage() {
  usePageTitle();
  const { t } = useTranslation();
  const { isDark, isUltra } = useTheme();
  const queryClient = useQueryClient();

  const entryQuery = useEntrypoints();
  const entrypoints = useMemo(() => entryQuery.data ?? [], [entryQuery.data]);

  const groupsQuery = useQuery({ queryKey: keys.clients.groups(), queryFn: fetchGroups });
  const groups = useMemo(() => groupsQuery.data ?? [], [groupsQuery.data]);
  const loading = groupsQuery.isFetching;
  const fetched = groupsQuery.data !== undefined || groupsQuery.isError;
  const fetchError = groupsQuery.error ? (groupsQuery.error as Error).message : '';

  const invalidate = useCallback(() => {
    queryClient.invalidateQueries({ queryKey: keys.clients.root() });
    queryClient.invalidateQueries({ queryKey: keys.entrypoints() });
  }, [queryClient]);

  const createMut = useMutation({
    mutationFn: (body: { tag: string; editBase: string }) => HttpUtil.post('/panel/api/clients/groups/save', body, { silent: true }),
    onSuccess: (msg) => { if (msg?.success) invalidate(); },
  });
  const { mutateAsync: deleteGroup } = useMutation({
    mutationFn: ({ id, uid, editBase }: GroupSummary) => HttpUtil.post('/panel/api/clients/groups/delete', { id, uid, editBase }, { silent: true }),
    onSuccess: (msg) => { if (msg?.success) invalidate(); },
  });


  const [createOpen, setCreateOpen] = useState(false);
  const fallbackBase = useEditBase(createOpen);
  const currentBase = groups[0]?.editBase ?? entrypoints[0]?.editBase;
  const [createBase, setCreateBase] = useState<string>();
  const createStale = createOpen && createBase !== currentBase;
  const [search, setSearch] = useState('');
  const [createName, setCreateName] = useState('');
  const [editOpen, setEditOpen] = useState(false);
  const [editTarget, setEditTarget] = useState<GroupSummary | null>(null);
  const [confirm, setConfirm] = useState<ConfirmState | null>(null);
  const [confirmBusy, setConfirmBusy] = useState(false);
  const confirmStale = !!confirm && (!confirm.group.uid || !confirm.group.editBase || !groups.some((g) =>
    g.id === confirm.group.id && g.uid === confirm.group.uid && g.editBase === confirm.group.editBase));

  const allClientsQuery = useAllClients(editOpen);
  const allClients = useMemo(() => allClientsQuery.data ?? [], [allClientsQuery.data]);

  const inboundLabel = useMemo(() => {
    const byId = new Map<number, string>();
    for (const e of entrypoints) byId.set(e.id, e.tag?.trim() || String(e.id));
    return (id: number) => byId.get(id) ?? String(id);
  }, [entrypoints]);

  const totalGroups = groups.length;
  const totalClients = useMemo(() => groups.reduce((a, g) => a + (g.clientCount || 0), 0), [groups]);
  const emptyGroups = useMemo(() => groups.filter((g) => (g.clientCount || 0) === 0).length, [groups]);

  const message = getMessage();

  function runConfirm() {
    if (!confirm || confirmBusy || confirmStale) return;
    setConfirmBusy(true);
    Promise.resolve(confirm.onOk())
      .finally(() => { setConfirmBusy(false); setConfirm(null); });
  }

  function openCreate() { setCreateBase(currentBase); setCreateName(''); setCreateOpen(true); }

  async function confirmCreate() {
    if (createMut.isPending || createStale) return;
    const name = createName.trim();
    if (!name) return;
    if (groups.some((g) => g.tag.toLowerCase() === name.toLowerCase())) {
      message.error(t('pages.groups.renameCollision', { name }));
      return;
    }
    const msg = await createMut.mutateAsync({ tag: name, editBase: createBase ?? fallbackBase() });
    if (msg?.success) { message.success(t('pages.groups.createSuccess', { name })); setCreateOpen(false); }
    else if (msg?.msg) message.error(msg.msg);
  }

  function openEdit(g: GroupSummary) { setEditTarget(g); setEditOpen(true); }

  const onDelete = useCallback((g: GroupSummary) => {
    setConfirm({
      group: g,
      title: t('pages.groups.deleteConfirmTitle', { name: g.tag }),
      content: t('pages.groups.deleteConfirmContent', { count: g.clientCount }),
      okText: t('delete'),
      onOk: async () => {
        const msg = await deleteGroup(g);
        if (msg?.success) {
          const affected = (msg.obj as { affected?: number } | undefined)?.affected ?? 0;
          message.success(t('pages.groups.deleteSuccess', { count: affected }));
        } else if (msg?.msg) message.error(msg.msg);
      },
    });
  }, [t, message, deleteGroup]);

  const columns = useMemo<ColumnDef<GroupSummary, unknown>[]>(() => [
    {
      id: 'actions',
      header: () => t('pages.clients.actions'),
      enableSorting: false,
      cell: ({ row }) => (
        <div className="row-actions">
          <Tooltip title={t('edit')}>
            <Button size="sm" icon={<EditOutlined />} onClick={() => openEdit(row.original)} />
          </Tooltip>
          <Tooltip title={t('pages.groups.deleteGroupOnly')}>
            <Button size="sm" className="row-delete" icon={<DeleteOutlined />} onClick={() => onDelete(row.original)} />
          </Tooltip>
        </div>
      ),
    },
    {
      accessorKey: 'tag',
      header: () => t('pages.groups.groupTag'),
      cell: ({ row }) => <Tag tone="primary">{row.original.tag}</Tag>,
    },
    {
      id: 'entrypoints',
      accessorFn: (g: GroupSummary) => (g.entrypointIds ?? []).length,
      header: () => t('pages.groups.inboundsInGroup'),
      cell: ({ row }) => {
        const ids = row.original.entrypointIds ?? [];
        if (ids.length === 0) return <span className="ds-muted">—</span>;
        return (
          <div className="gp-chips">
            {ids.map((id) => <Tag key={id} tone="warning">{inboundLabel(id)}</Tag>)}
          </div>
        );
      },
    },
    {
      accessorKey: 'clientCount',
      header: () => t('pages.groups.clientCount'),
      cell: ({ row }) => (
        <Tag tone={(row.original.clientCount || 0) > 0 ? 'success' : 'neutral'}>
          {row.original.clientCount || 0}
        </Tag>
      ),
    },
  ], [t, inboundLabel, onDelete]);

  const isMobile = useCompactAdmin();
  const query = search.trim().toLowerCase();
  const visible = query && isMobile ? groups.filter((group) =>
    group.tag.toLowerCase().includes(query) ||
    group.entrypointIds?.some((id) => inboundLabel(id).toLowerCase().includes(query))) : groups;

  const pageClass = ['groups-page', isDark && 'is-dark', isUltra && 'is-ultra'].filter(Boolean).join(' ');

  return (
    <TooltipProvider>
      <div className={`section-content-wrapper groups-section-wrapper ${pageClass}`}>
        {!fetched ? (
          <div className="ds-table__empty">{t('loading')}</div>
        ) : fetchError ? (
          <Card>
            <div style={{ textAlign: 'center', padding: 24 }}>
              <h3>{t('somethingWentWrong')}</h3>
              <p className="ds-muted">{fetchError}</p>
              <Button variant="primary" loading={loading} onClick={() => groupsQuery.refetch()}>{t('refresh')}</Button>
            </div>
          </Card>
        ) : (
          <div className="page-stack">
            <Card>
              <div className="ds-stats-grid">
                <Stat title={t('pages.groups.totalGroups')} value={totalGroups} prefix={<TagsOutlined />} />
                <Stat title={t('pages.groups.totalGroupedClients')} value={totalClients} prefix={<TeamOutlined />} />
                <Stat title={t('pages.groups.emptyGroups')} value={emptyGroups} prefix={<InboxOutlined />} />
              </div>
            </Card>

            {!isMobile && (
              <div className="clients-add">
                <div className="vertical-tabs-container">
                  <button type="button" className="vtab-btn is-active" onClick={openCreate}>
                    <span className="vtab-icon"><PlusOutlined /></span>
                    {t('pages.groups.addGroup')}
                  </button>
                </div>
              </div>
            )}

            {isMobile ? (
              <Card flush>
                <div className="mc-head">
                  <AdminSearch label={t('adminSearch.groups')} value={search} onChange={setSearch} />
                  <button type="button" className="mc-add" aria-label={t('pages.groups.addGroup')} onClick={openCreate}>
                    <PlusOutlined />
                  </button>
                </div>
                <div className="mc-list">
                  {visible.length === 0 && (
                    <div className="card-empty"><TagsOutlined style={{ fontSize: 28, opacity: 0.5 }} /><div>{t('noData')}</div></div>
                  )}
                  {visible.map((g) => {
                    const ids = g.entrypointIds ?? [];
                    return (
                      <div key={g.uid || g.id} className="mc is-plain">
                        <button type="button" className="mc__open" onClick={() => openEdit(g)}>
                          <span className="mc__body">
                            <span className="mc__name">{g.tag}</span>
                            <span className="mc__sub">
                              <span className={ids.length ? 'is-group' : ''}>{ids.length ? ids.map(inboundLabel).join(', ') : t('pages.groups.noEntrypoints', { defaultValue: 'No entry points' })}</span>
                              <span>{t('pages.groups.clientCount')}: {g.clientCount || 0}</span>
                            </span>
                          </span>
                        </button>
                        <span className="mc__end">
                          <button type="button" className="mc-icon is-danger" aria-label={`${t('pages.groups.deleteGroupOnly')} · ${g.tag}`} onClick={() => onDelete(g)}>
                            <DeleteOutlined />
                          </button>
                        </span>
                      </div>
                    );
                  })}
                </div>
              </Card>
            ) : (
            <Card flush>
              <div className="group-table" style={{ padding: '0 4px 4px' }}>
                <DataTable
                  data={groups}
                  columns={columns}
                  getRowId={(g) => g.uid || String(g.id)}
                  empty={
                    <>
                      <TagsOutlined style={{ fontSize: 28 }} />
                      <div>{t('noData')}</div>
                    </>
                  }
                />
              </div>
            </Card>
            )}
          </div>
        )}

        <Dialog
          open={createOpen}
          onOpenChange={setCreateOpen}
          title={t('pages.groups.addGroup')}
          okText={t('create')}
          okDisabled={createStale || !createName.trim()}
          confirmLoading={createMut.isPending}
          onOk={confirmCreate}
        >
          {createStale && <p className="ms-error" role="alert">{faultDetail('A106', t, t('editConflict'))}</p>}
          <Field label={t('pages.groups.groupTag')}>
            <Input
              value={createName}
              disabled={createMut.isPending}
              onChange={(e) => setCreateName(e.target.value)}
              onKeyDown={(e) => e.key === 'Enter' && !e.nativeEvent.isComposing && confirmCreate()}
              placeholder={t('pages.clients.groupPlaceholder')}
              autoFocus={!phone()}
            />
          </Field>
        </Dialog>

        <Dialog
          open={confirm !== null}
          onOpenChange={(o) => !o && setConfirm(null)}
          title={confirm?.title ?? ''}
          okText={confirm?.okText ?? t('delete')}
          okDisabled={confirmStale}
          okDanger
          confirmLoading={confirmBusy}
          onOk={runConfirm}
        >
          <p style={{ margin: 0 }}>{confirm?.content}</p>
          {confirmStale && <p className="ms-error" role="alert">{faultDetail('A106', t, t('editConflict'))}</p>}
        </Dialog>

        <LazyMount when={editOpen}>
          <GroupEditModal
            open={editOpen}
            group={editTarget}
            groups={groups}
            entrypoints={entrypoints}
            clients={allClients}
            loading={allClientsQuery.isPending || entryQuery.isPending}
            loadError={allClientsQuery.error?.message || entryQuery.error?.message}
            retry={() => { void allClientsQuery.refetch(); void entryQuery.refetch(); }}
            onClose={() => setEditOpen(false)}
            onSaved={invalidate}
          />
        </LazyMount>
      </div>
    </TooltipProvider>
  );
}
