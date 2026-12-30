import { unit } from '@/lib/unit';
import { faultText } from '@/lib/notice';
import { useCallback, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import {
  CloudSyncOutlined,
  ClusterOutlined,
  DeleteOutlined,
  EditOutlined,
  ExclamationCircleOutlined,
  EyeInvisibleOutlined,
  EyeOutlined,
  PlusOutlined,
  ReloadOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';

import {
  Button,
  Card,
  DataTable,
  Dialog,
  Switch,
  Tag,
  Tooltip,
  TooltipProvider,
  type ColumnDef,
} from '@/components/ds';
import { cellOf } from '@/components/ui';
import { useHold } from '@/hooks/useHold';
import { AdminSearch } from '@/components/ui/AdminSearch';
import type { NodeRecord } from '@/api/queries/useNodesQuery';
interface NodeListProps {
  nodes: NodeRecord[];
  readOnly: boolean;
  loading?: boolean;
  isMobile?: boolean;
  onAdd: () => void;
  onEdit: (node: NodeRecord) => void;
  onDelete: (node: NodeRecord) => void;
  onProbe: (node: NodeRecord) => void;
  onSync: (node: NodeRecord) => void;
  onToggleEnable: (node: NodeRecord, next: boolean) => void;
}

interface NodeRow extends NodeRecord {
  url: string;
  key: number;
}

function HStack({ gap = 8, children }: { gap?: number; children: ReactNode }) {
  return <span style={{ display: 'inline-flex', alignItems: 'center', gap }}>{children}</span>;
}

function StatusDot({ status }: { status?: string }) {
  if (status === 'online') return <span className="online-dot" />;
  const color = status === 'offline'
    ? 'var(--color-error)'
    : status === 'waiting' || status === 'joining' ? 'var(--color-warning)' : 'var(--text-3)';
  return <span style={{ display: 'inline-block', width: 8, height: 8, borderRadius: '50%', background: color }} />;
}

function StatusLabel({ status }: { status?: string }) {
  const { t } = useTranslation();
  const color = status === 'online'
    ? 'var(--color-success)'
    : status === 'waiting' || status === 'joining' ? 'var(--color-warning)' : undefined;
  return (
    <span style={color ? { color } : undefined}>
      {t(`pages.nodes.statusValues.${status || 'unknown'}`)}
    </span>
  );
}

function dotOf(n: NodeRecord) {
  if (!n.enable) return 'disabled';
  if (n.status === 'online') return 'online';
  if (n.status === 'waiting' || n.status === 'joining') return 'expiring';
  return 'depleted';
}

function formatUptime(secs?: number): string {
  if (!secs) return '-';
  const days = Math.floor(secs / 86400);
  const hours = Math.floor((secs % 86400) / 3600);
  if (days > 0) return `${days}${unit('d')} ${hours}${unit('h')}`;
  const mins = Math.floor((secs % 3600) / 60);
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

function useRelativeTime() {
  const { t } = useTranslation();
  return (unixSeconds?: number) => {
    if (!unixSeconds) return t('pages.nodes.never');
    const diffSec = Math.max(0, Math.floor(Date.now() / 1000 - unixSeconds));
    if (diffSec < 5) return t('pages.nodes.justNow');
    if (diffSec < 60) return `${diffSec}s`;
    if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}${unit('h')}`;
    return `${Math.floor(diffSec / 86400)}d`;
  };
}

export default function NodeList({
  nodes,
  readOnly,
  isMobile = false,
  onAdd,
  onEdit,
  onDelete,
  onProbe,
  onSync,
  onToggleEnable,
}: NodeListProps) {
  const { t } = useTranslation();
  const relativeTime = useRelativeTime();
  const published = useMemo(() => nodes.reduce((top, n) => n.online && !n.mismatch && !n.pendingUntil ?
    Math.max(top, n.revision ?? 0) : top, 0), [nodes]);
  const conflicts = useMemo(() => {
    const seen = new Map<number, string>();
    const result = new Set<number>();
    for (const n of nodes) {
      if (!n.online || n.mismatch || n.pendingUntil || !n.digest || n.revision === undefined) continue;
      const previous = seen.get(n.revision);
      if (previous && previous !== n.digest) result.add(n.revision);
      seen.set(n.revision, n.digest);
    }
    return result;
  }, [nodes]);

  const [showAddress, setShowAddress] = useState(false);
  const hold = useHold();
  const [openedUid, setOpenedUid] = useState<string>();
  const [search, setSearch] = useState('');
  const [issuesOnly, setIssuesOnly] = useState(false);
  const role = useCallback((n: NodeRecord) => n.role === 'egress' ? t('pages.nodes.roleEgress')
    : n.role === 'ingress' ? t('pages.nodes.roleIngress') : '—', [t]);

  const dataSource = useMemo<NodeRow[]>(
    () => nodes
      .map((n) => ({
        ...n,
        url: `qd://${n.address?.includes(':') && !n.address.startsWith('[') ? '[' + n.address + ']' : n.address}:${n.port}`,
        key: n.id,
      }))
      .sort((a, b) => {
        const side = (n: NodeRow) => ((n as { role?: string }).role === 'egress' ? 1 : 0);
        return side(a) - side(b) || (a.tag || '').localeCompare(b.tag || '');
      }),
    [nodes],
  );

  const columns = useMemo<ColumnDef<NodeRow, unknown>[]>(() => [
    {
      id: 'actions',
      header: () => t('pages.nodes.actions'),
      cell: ({ row }) => {
        const record = row.original;
        return (
          <div className="row-actions">
            <Tooltip title={t('edit')}>
              <Button size="sm" icon={<EditOutlined />} onClick={() => onEdit(record)} />
            </Tooltip>
            <Tooltip title={t('pages.nodes.syncNode', { defaultValue: 'Copy the network database onto this node' })}>
              <Button size="sm" icon={<CloudSyncOutlined />} disabled={!record.online || !!record.pendingUntil || !!record.busy} onClick={() => onSync(record)} />
            </Tooltip>
            <Tooltip title={t('delete')}>
              <Button size="sm" className="row-delete" disabled={readOnly} icon={<DeleteOutlined />} onClick={() => onDelete(record)} />
            </Tooltip>
          </div>
        );
      },
    },
    {
      id: 'enable',
      size: 80,
      accessorFn: (n: NodeRow) => (n.enable ? 1 : 0),
      header: () => t('pages.nodes.enable'),
      cell: ({ row }) => (
        <Switch aria-label={`${t('pages.nodes.enable')} · ${row.original.tag}`} disabled={readOnly} checked={!!row.original.enable} onChange={(v) => onToggleEnable(row.original, v)} />
      ),
    },
    {
      id: 'tag',
      accessorFn: (n: NodeRow) => n.tag || '',
      header: () => t('pages.nodes.name'),
      cell: ({ row }) => (
        <div className="name-cell">
          <span className="name">{row.original.tag}</span>
        </div>
      ),
    },
    {
      id: 'url',
      accessorFn: (n: NodeRow) => n.url,
      header: () => (
        <span className="address-header">
          {t('pages.nodes.address')}
          <Tooltip title={t('pages.index.toggleIpVisibility')}>
            {showAddress ? (
              <EyeOutlined className="ip-toggle-icon" onClick={() => setShowAddress(false)} />
            ) : (
              <EyeInvisibleOutlined className="ip-toggle-icon" onClick={() => setShowAddress(true)} />
            )}
          </Tooltip>
        </span>
      ),
      cell: ({ row }) => (
        <span className={showAddress ? 'address-visible' : 'address-hidden'}>{row.original.url}</span>
      ),
    },
    {
      id: 'status',
      accessorFn: (n: NodeRow) => n.status || '',
      header: () => t('pages.nodes.status'),
      cell: ({ row }) => {
        const record = row.original;
        return (
          <HStack gap={6}>
            <StatusDot status={record.status} />
            <StatusLabel status={record.status} />
            {record.lastError && (
              <Tooltip title={faultText(record.code, t, record.lastError)}>
                <ExclamationCircleOutlined style={{ color: 'var(--color-warning)' }} />
              </Tooltip>
            )}
            {record.status === 'offline' && (
              <Button size="sm" icon={<ReloadOutlined />} onClick={() => onProbe(record)}>
                {t('pages.nodes.reconnect')}
              </Button>
            )}
          </HStack>
        );
      },
    },
    {
      id: 'role',
      accessorFn: (n: NodeRow) => ((n as { role?: string }).role === 'egress' ? 1 : 0),
      header: () => t('pages.nodes.role', { defaultValue: 'Role' }),
      cell: ({ row }) => role(row.original),
    },
    {
      id: 'revision',
      accessorFn: (n: NodeRow) => n.appliedRevision || 0,
      header: () => t('pages.nodes.revision'),
      cell: ({ row }) => {
        const n = row.original;
        const applied = n.appliedRevision ?? n.revision ?? 0;
        if (!n.online) return <Tag>{n.lastHeartbeat ? applied : '—'}</Tag>;
        if (n.mismatch || conflicts.has(applied)) return <Tag tone="warning">{applied} · {n.digest?.slice(0, 8)}</Tag>;
        if (n.pendingUntil || n.busy) return <Tag tone="warning">{t('pages.nodes.busy.' + (n.pendingUntil ? 'restore' : n.busy))}</Tag>;
        if (n.restoreSplit && n.restore) return <Tag tone="warning">r{applied} · {t('pages.index.receipt.' + n.restore.state)}</Tag>;
        if (!n.digest) return <Tag tone="warning">{t('pages.nodes.neverApplied')}</Tag>;
        if (applied >= published) return <Tag tone="success">{applied}</Tag>;
        return (
          <Tooltip title={t('pages.nodes.behindBy', { n: published - applied, current: published })}>
            <Tag tone="warning">{applied} / {published}</Tag>
          </Tooltip>
        );
      },
    },
    {
      id: 'uptime',
      accessorFn: (n: NodeRow) => n.uptimeSecs || 0,
      header: () => t('pages.nodes.uptime'),
      cell: ({ row }) => formatUptime(row.original.uptimeSecs),
    },
    {
      id: 'clients',
      accessorFn: (n: NodeRow) => n.onlineCount || 0,
      header: () => t('clients'),
      cell: ({ row }) => {
        const online = row.original.onlineCount || 0;
        const total = row.original.clientCount || 0;
        return (
          <Tag tone={online > 0 ? 'primary' : 'neutral'}>
            {online} / {total}
          </Tag>
        );
      },
    },
    {
      id: 'latency',
      accessorFn: (n: NodeRow) => n.latencyMs || 0,
      header: () => t('pages.nodes.latency'),
      cell: ({ row }) => {
        const record = row.original;
        const ms = record.latencyMs || 0;
        return (
          <HStack gap={6}>
            <Tooltip title={t('pages.nodes.probe')}>
              <Button size="sm" icon={<ThunderboltOutlined />} onClick={() => onProbe(record)} />
            </Tooltip>
            <Tooltip title={`${t('pages.nodes.lastHeartbeat')}: ${relativeTime(record.lastHeartbeat)}`}>
              <Tag tone={ms > 0 ? 'success' : 'neutral'}>{ms > 0 ? `${ms} ${unit('ms')}` : '—'}</Tag>
            </Tooltip>
          </HStack>
        );
      },
    },
  ], [t, showAddress, relativeTime, published, conflicts, role, readOnly, onToggleEnable, onProbe, onSync, onEdit, onDelete]);

  const opened = dataSource.find((n) => n.uid && n.uid === openedUid);
  const query = search.trim().toLowerCase();
  const issues = dataSource.filter((n) => !n.online || n.mismatch || n.pendingUntil || n.localCopy || n.restoreSplit || !n.digest ||
    (n.revision ?? 0) < published || conflicts.has(n.revision ?? 0));
  const visible = (issuesOnly ? issues : dataSource).filter((n) => !query ||
    [n.tag, n.address, n.role, role(n)].some((value) => value?.toLowerCase().includes(query)));

  function closeDetails() {
    setOpenedUid(undefined);
    setShowAddress(false);
  }

  return (
    <TooltipProvider>
      <>
      {!isMobile && (
        <div className="clients-add">
          <div className="vertical-tabs-container">
            <button type="button" className="vtab-btn is-active" onClick={onAdd}>
              <span className="vtab-icon"><PlusOutlined /></span>
              {t('pages.nodes.addNode')}
            </button>
          </div>
        </div>
      )}

      <Card flush>
        {isMobile ? (
          <>
            <div className="mc-head">
              <AdminSearch label={t('adminSearch.nodes')} value={search} onChange={setSearch} />
              <button type="button" className="mc-add" aria-label={t('pages.nodes.addNode')} onClick={onAdd}>
                <PlusOutlined />
              </button>
            </div>
            {(issuesOnly || issues.length > 0) && (
              <div className="mc-results">
                <span aria-live="polite">{t('pages.clients.showingCount', { shown: visible.length, total: dataSource.length })}</span>
                <button type="button" aria-pressed={issuesOnly} onClick={() => setIssuesOnly(!issuesOnly)}>
                  {t('adminSearch.issues')} · {issues.length}
                </button>
              </div>
            )}
            <div className="mc-list">
              {visible.length === 0 && (
                <div className="card-empty">
                  <ClusterOutlined style={{ fontSize: 28, opacity: 0.5 }} />
                  <div>{t('noData')}</div>
                </div>
              )}
              {visible.map((record) => {
                const applied = record.appliedRevision ?? record.revision ?? 0;
                const lagging = record.online && !record.mismatch && !record.pendingUntil && applied < published;
                const ms = record.latencyMs || 0;
                const task = record.pendingUntil ? 'restore' : record.busy;
                const reason = record.lastError ? faultText(record.code, t, record.lastError)
                  : task ? [t('pages.nodes.busy.' + task), record.actor].filter(Boolean).join(' · ')
                  : record.restoreSplit && record.restore ? t('pages.index.receipt.' + record.restore.state)
                  : record.localCopy || conflicts.has(applied) ? t('pages.nodes.different')
                  : !record.digest ? t('pages.nodes.neverApplied')
                  : lagging ? t('pages.nodes.behindBy', { n: published - applied, current: published }) : '';
                return (
                  <div key={record.uid || record.id} className="mc">
                    <button type="button" className="mc__open" {...hold(() => {
                      setShowAddress(false);
                      setOpenedUid(record.uid);
                    }, () => onEdit(record))}>
                      <span className={`mc__dot is-${dotOf(record)}`} />
                      <span className="mc__body">
                        <span className="mc__name">{record.tag}</span>
                        <span className="mc__sub">
                          <span>{role(record)}</span>
                          {record.status === 'online' && <span>{formatUptime(record.uptimeSecs)}</span>}
                          <span>{record.onlineCount || 0} / {record.clientCount || 0}</span>
                          <span>{record.status === 'online' && ms > 0 ? `${ms} ${unit('ms')}` : t(`pages.nodes.statusValues.${record.status || 'unknown'}`)}</span>
                          {record.online && <span>r{applied}</span>}
                        </span>
                        {reason && <span className="mc__note is-warning">{reason}</span>}
                      </span>
                    </button>
                    <span className="mc__end">{cellOf(columns, 'enable', record)}</span>
                  </div>
                );
              })}
            </div>
            <Dialog
              open={!!opened}
              onOpenChange={(o) => !o && closeDetails()}
              title={opened?.tag ?? ''}
              autoHeight
              footer={opened && (
                <div className="ms-foot">
                  <Button danger disabled={readOnly} onClick={() => { closeDetails(); onDelete(opened); }}>{t('delete')}</Button>
                  <Button icon={<CloudSyncOutlined />} disabled={!opened.online || !!opened.pendingUntil || !!opened.busy} onClick={() => { closeDetails(); onSync(opened); }}>
                    {t('pages.nodes.sync', { defaultValue: 'Sync' })}
                  </Button>
                  <Button variant="primary" onClick={() => { closeDetails(); onEdit(opened); }}>{t('edit')}</Button>
                </div>
              )}
            >
              {opened && (
                <div className="ms">
                  <div className="ms-status">
                    <span className={`mc__dot is-${dotOf(opened)}`} />
                    <StatusLabel status={opened.status} />
                    {opened.status === 'offline' && (
                      <Button size="sm" icon={<ReloadOutlined />} onClick={() => onProbe(opened)}>{t('pages.nodes.reconnect')}</Button>
                    )}
                    <span className="ms-status__state">{opened.enable ? t('enabled') : t('disabled')}</span>
                  </div>
                  {opened.lastError && (
                    <div className="ms-error"><ExclamationCircleOutlined /> {faultText(opened.code, t, opened.lastError)}</div>
                  )}
                  <section className="ms-sec">
                    <div className="ms-row">
                      <span className="ms-row__key">{t('pages.nodes.address')}</span>
                      <span className="ms-row__val is-mono is-wrap">
                        <span className={showAddress ? 'address-visible' : 'address-hidden'}>{opened.url}</span>
                      </span>
                      <button type="button" className="mc-icon" aria-label={t('pages.index.toggleIpVisibility')} onClick={() => setShowAddress(!showAddress)}>
                        {showAddress ? <EyeOutlined /> : <EyeInvisibleOutlined />}
                      </button>
                    </div>
                    <div className="ms-row">
                      <span className="ms-row__key">{t('pages.nodes.role')}</span>
                      <span className="ms-row__val">{role(opened)}</span>
                    </div>
                    <div className="ms-row">
                      <span className="ms-row__key">{t('pages.nodes.revision')}</span>
                      <span className="ms-row__val">{cellOf(columns, 'revision', opened)}</span>
                    </div>
                    <div className="ms-row">
                      <span className="ms-row__key">{t('pages.nodes.uptime')}</span>
                      <span className="ms-row__val">{formatUptime(opened.uptimeSecs)}</span>
                    </div>
                    <div className="ms-row">
                      <span className="ms-row__key">{t('clients')}</span>
                      <span className="ms-row__val">{opened.onlineCount || 0} / {opened.clientCount || 0}</span>
                    </div>
                    <div className="ms-row">
                      <span className="ms-row__key">{t('pages.nodes.latency')}</span>
                      <span className="ms-row__val">{(opened.latencyMs || 0) > 0 ? `${opened.latencyMs} ${unit('ms')}` : '—'}</span>
                      <button type="button" className="mc-icon" aria-label={t('pages.nodes.probe')} onClick={() => onProbe(opened)}>
                        <ThunderboltOutlined />
                      </button>
                    </div>
                    <div className="ms-row">
                      <span className="ms-row__key">{t('pages.nodes.lastHeartbeat')}</span>
                      <span className="ms-row__val">{relativeTime(opened.lastHeartbeat)}</span>
                    </div>
                  </section>
                </div>
              )}
            </Dialog>
          </>
        ) : (
          <div className="node-table" style={{ padding: '0 4px 4px' }}>
            <DataTable<NodeRow>
              data={dataSource}
              columns={columns}
              getRowId={(n) => n.uid || String(n.id)}
              empty={
                <>
                  <ClusterOutlined style={{ fontSize: 32, marginBottom: 8 }} />
                  <div>{t('noData')}</div>
                </>
              }
            />
          </div>
        )}
      </Card>
      </>
    </TooltipProvider>
  );
}
