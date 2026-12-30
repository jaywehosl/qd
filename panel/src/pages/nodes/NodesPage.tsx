import { unit } from '@/lib/unit';
import { useCallback, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import {
  CloseCircleOutlined,
  CloudServerOutlined,
  ThunderboltOutlined,
  WifiOutlined,
} from '@ant-design/icons';

import { Button, Card, Dialog, Stat, Switch } from '@/components/ds';
import RemovedNodes from './RemovedNodes';
import { useTheme } from '@/hooks/useTheme';
import { useCompactAdmin } from '@/hooks/useMediaQuery';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import type { NodeRecord } from '@/api/queries/useNodesQuery';
import { useNodeMutations } from '@/api/queries/useNodeMutations';
import NodeList from './NodeList';
import NodeFormModal from './NodeFormModal';
import { getMessage } from '@/utils/messageBus';
import { faultText } from '@/lib/notice';
import NodeSyncDialog from './NodeSyncDialog';

interface ConfirmState {
  node: NodeRecord;
  title: string;
  content: string;
  groups: NodeRecord['lastEntryGroups'];
  okText: string;
  onOk: (clean: boolean) => void | Promise<void>;
}

export default function NodesPage() {
  const { t } = useTranslation();
  const { isDark, isUltra } = useTheme();
  const isMobile = useCompactAdmin();
  const message = getMessage();

  const { nodes, loading, fetched, fetchError, refetch, totals } = useNodesQuery();
  const { create, update, remove, setEnable, probe } = useNodeMutations();
  const blocked = nodes.some((n) => n.membershipPending) ? faultText('A114', t)
    : nodes.some((n) => n.code === 'A113') ? faultText('A113', t)
    : nodes.some((n) => n.online && (n.busy || n.pendingUntil)) ? t('pages.nodes.readOnly') : '';
  const readOnly = !!blocked;

  const [formOpen, setFormOpen] = useState(false);
  const [formMode, setFormMode] = useState<'add' | 'edit'>('add');
  const [formNode, setFormNode] = useState<NodeRecord | null>(null);
  const [confirm, setConfirm] = useState<ConfirmState | null>(null);
  const [confirmBusy, setConfirmBusy] = useState(false);
  const [clean, setClean] = useState(false);
  const [manage, setManage] = useState<string | null>(null);
  const [statsOpen, setStatsOpen] = useState(false);
  const [syncTarget, setSyncTarget] = useState<NodeRecord | null>(null);

  function unavailable(saved?: NodeRecord | null) {
    if (!saved) return blocked;
    const current = nodes.find((n) => n.id === saved.id && n.uid === saved.uid);
    if (!current) return t('pages.nodes.noLongerListed', { node: saved.tag || saved.address || saved.id });
    if (current.editBase !== saved.editBase) return t('pages.nodes.formChanged');
    return blocked;
  }

  const live = nodes.filter((n) => n.online && !n.mismatch && !n.pendingUntil && n.digest);
  const different = live.some((n) => n.revision !== live[0].revision || n.digest !== live[0].digest);
  const confirmReason = unavailable(confirm?.node) || (different ? t('pages.nodes.removeConflict') : '');
  const formReason = unavailable(formNode);

  function runConfirm() {
    if (!confirm || confirmReason || confirmBusy) return;
    setConfirmBusy(true);
    Promise.resolve(confirm.onOk(clean)).finally(() => { setConfirmBusy(false); setConfirm(null); });
  }

  const onAdd = useCallback(() => { setFormMode('add'); setFormNode(null); setFormOpen(true); }, []);
  const onEdit = useCallback((node: NodeRecord) => { setFormMode('edit'); setFormNode({ ...node }); setFormOpen(true); }, []);

  const onSave = useCallback(async (payload: Partial<NodeRecord>) => {
    if (formMode === 'edit' && formNode?.id) return update(formNode.id, payload);
    return create(payload);
  }, [formMode, formNode, update, create]);

  const onDelete = useCallback((node: NodeRecord) => {
    setClean(false);
    setConfirm({
      node,
      title: t('pages.nodes.deleteConfirmTitle', { name: node.tag }),
      content: t('pages.nodes.deleteConfirmContent'),
      groups: node.lastEntryGroups,
      okText: t('delete'),
      onOk: async (thenClean) => {
        const msg = await remove(node);
        if (msg?.success) {
          message.success(t('pages.nodes.toasts.deleted'));
          if (thenClean) setManage(node.uid || '');
        }
      },
    });
  }, [t, remove, message]);

  const onProbe = useCallback(async (node: NodeRecord) => {
    const msg = await probe(node);
    if (msg?.success && msg.obj) {
      if (msg.obj.status === 'online') message.success(t('pages.nodes.connectionOk', { ms: msg.obj.latencyMs }));
      else message.error(faultText(msg.obj.code, t, msg.obj.error || t('pages.nodes.toasts.probeFailed'), node.tag));
    }
  }, [probe, t, message]);

  const onToggleEnable = useCallback(async (node: NodeRecord, next: boolean) => {
    await setEnable(node, next);
  }, [setEnable]);



  const pageClass = useMemo(
    () => ['nodes-page', isDark && 'is-dark', isUltra && 'is-ultra'].filter(Boolean).join(' '),
    [isDark, isUltra],
  );

  return (
    <div className={`section-content-wrapper nodes-section-wrapper ${pageClass}`}>
      {!fetched ? (
        <div className="ds-table__empty">{t('loading')}</div>
      ) : fetchError ? (
        <Card>
          <div style={{ textAlign: 'center', padding: 24 }}>
            <h3>{t('somethingWentWrong')}</h3>
            <p className="ds-muted">{fetchError}</p>
            <Button variant="primary" loading={loading} onClick={() => refetch()}>{t('refresh')}</Button>
          </div>
        </Card>
      ) : (
        <div className="page-stack">
          <Card>
            {isMobile ? (
              <button type="button" className={`ds-stats-grid is-fold${statsOpen ? ' is-open' : ''}`} aria-expanded={statsOpen} onClick={() => setStatsOpen(!statsOpen)}>
                <Stat title={t('pages.nodes.onlineNodes')} value={totals.online} prefix={<WifiOutlined />} />
                <Stat title={t('pages.nodes.avgLatency')} value={totals.avgLatency > 0 ? `${totals.avgLatency} ${unit('ms')}` : '-'} prefix={<ThunderboltOutlined />} />
                <Stat title={t('pages.nodes.offlineNodes')} value={totals.offline} prefix={<CloseCircleOutlined style={{ color: 'var(--color-error)' }} />} />
                <Stat title={t('pages.nodes.totalNodes')} value={totals.total} prefix={<CloudServerOutlined />} />
              </button>
            ) : (
              <div className="ds-stats-grid">
                <Stat title={t('pages.nodes.totalNodes')} value={totals.total} prefix={<CloudServerOutlined />} />
                <Stat title={t('pages.nodes.onlineNodes')} value={totals.online} prefix={<WifiOutlined />} />
                <Stat title={t('pages.nodes.offlineNodes')} value={totals.offline} prefix={<CloseCircleOutlined style={{ color: 'var(--color-error)' }} />} />
                <Stat title={t('pages.nodes.avgLatency')} value={totals.avgLatency > 0 ? `${totals.avgLatency} ${unit('ms')}` : '-'} prefix={<ThunderboltOutlined />} />
              </div>
            )}
          </Card>

          <div className="ssh-manage"><Button onClick={() => setManage('')}>{t('pages.nodes.ssh.manage')}</Button></div>
          <NodeList
            nodes={nodes}
            readOnly={readOnly}
            loading={loading}
            isMobile={isMobile}
            onAdd={onAdd}
            onEdit={onEdit}
            onDelete={onDelete}
            onProbe={onProbe}
            onSync={setSyncTarget}
            onToggleEnable={onToggleEnable}
          />
        </div>
      )}

      {manage !== null && <RemovedNodes focus={manage} onClose={() => setManage(null)} />}
      <Dialog
        open={confirm !== null}
        onOpenChange={(o) => !o && setConfirm(null)}
        title={confirm?.title ?? ''}
        okText={confirm?.okText ?? t('confirm')}
        okDanger
        okDisabled={!!confirmReason}
        confirmLoading={confirmBusy}
        onOk={runConfirm}
      >
        <p style={{ margin: 0 }}>{confirm?.content}</p>
        {confirmReason && <p role="status" className="ds-muted">{confirmReason}</p>}
        <div className="ssh-choice">
          <Switch checked={clean} disabled={confirmBusy || !!confirmReason} id="ssh-clean" onChange={setClean} />
          <label htmlFor="ssh-clean">{t('pages.nodes.ssh.thenClean')}</label>
        </div>
        {clean && <span>{t('pages.nodes.ssh.separate')}</span>}
        {confirm && !confirm.groups && (
          <p role="alert" style={{ color: 'var(--color-warning)', marginBottom: 0 }}>
            {t('pages.nodes.deleteUnknownImpact')}
          </p>
        )}
        {confirm?.groups && confirm.groups.length > 0 && (
          <div role="alert" style={{ marginTop: 16, overflowWrap: 'anywhere' }}>
            <strong style={{ color: 'var(--color-error)' }}>
              {t('pages.nodes.deleteLastEntry')}
            </strong>
            <ul style={{ margin: '8px 0', paddingInlineStart: 20, maxHeight: '24dvh', overflowY: 'auto' }}>
              {confirm.groups.map((group) => (
                <li key={group.tag}>{group.tag} · {t('pages.nodes.deleteGroupSize', { total: group.clients })}</li>
              ))}
            </ul>
            {t('pages.nodes.deleteLastEntryAdvice')}
          </div>
        )}
      </Dialog>

      {syncTarget && (
        <NodeSyncDialog
          target={syncTarget}
          nodes={nodes}
          onClose={() => setSyncTarget(null)}
          onApplied={() => { setSyncTarget(null); void refetch(); }}
        />
      )}
      <NodeFormModal
        open={formOpen}
        readOnly={!!formReason}
        reason={formReason}
        mode={formMode}
        node={formNode}
        taken={nodes.map((n) => n.tag ?? '').filter((name) => name !== '')}
        usedIds={nodes.map((n) => n.id)}
        usedSlots={nodes.map((n) => n.natSlot ?? -1).filter((slot) => slot >= 0)}
        save={onSave}
        onOpenChange={setFormOpen}
      />
    </div>
  );
}
