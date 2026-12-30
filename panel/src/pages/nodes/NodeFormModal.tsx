import { useEditBase } from '@/hooks/useEditBase';
import { useEffect, useMemo, useState } from 'react';
import { useCompactAdmin } from '@/hooks/useMediaQuery';
import { useTranslation } from 'react-i18next';
import { CopyOutlined } from '@ant-design/icons';

import { Button, Dialog, Field, Input, Select, Tag, Tooltip, TooltipProvider } from '@/components/ds';
import { getMessage } from '@/utils/messageBus';
import { ClipboardManager, HttpUtil } from '@/utils';
import { useFormSeed } from '@/hooks/useFormSeed';
import type { NodeRecord } from '@/api/queries/useNodesQuery';
import type { Msg } from '@/utils';
import { NodeEditSchema, NodeFormSchema, type NodeFormValues } from '@/schemas/node';
import SSHHostCheck, { type TrustedSSH } from './SSHHostCheck';
import SSHInstallDialog, { type Deployment } from './SSHInstallDialog';
import { installCommand } from './installCommand';

type Mode = 'add' | 'edit';

interface NodeFormModalProps {
  open: boolean;
  readOnly: boolean;
  reason?: string;
  mode: Mode;
  node: NodeRecord | null;
  taken?: string[];
  usedIds?: number[];
  usedSlots?: number[];
  save: (payload: Partial<NodeRecord>) => Promise<Msg<unknown>>;
  onOpenChange: (open: boolean) => void;
}

type NamePools = { ingress: string[]; egress: string[] };

interface NetworkIdentity {
  key?: string;
  adminUuid?: string;
  adminTag?: string;
  version?: string;
}

function newUuid(): string {
  return crypto.randomUUID();
}

function defaultValues(): NodeFormValues {
  return {
    id: 0,
    uuid: newUuid(),
    tag: '',
    role: 'ingress',
    dnsPrimary: '',
    dnsSecondary: '',
    authority: '',
    certPath: '',
    keyPath: '',
    address: '',
    port: 443,
    networkKey: '',
    enable: true,
    natSlot: -1,
  };
}

const NAT_SLOTS = 32;

function firstFreeSlot(used: number[]): number {
  for (let slot = 0; slot < NAT_SLOTS; slot++) {
    if (!used.includes(slot)) return slot;
  }
  return -1;
}

export default function NodeFormModal({
  open,
  readOnly,
  reason,
  mode,
  node,
  taken = [],
  usedIds = [],
  usedSlots = [],
  save,
  onOpenChange,
}: NodeFormModalProps) {
  const { t } = useTranslation();
  const message = getMessage();
  const editBase = useEditBase(open);
  const isEdit = mode === 'edit';

  const [values, setValues] = useState<NodeFormValues>(defaultValues);
  const [submitting, setSubmitting] = useState(false);
  const [deployment, setDeployment] = useState<Deployment | null>(null);
  const [script, setScript] = useState('');
  const [pools, setPools] = useState<NamePools>({ ingress: [], egress: [] });
  const [identity, setIdentity] = useState({ adminUuid: '', adminTag: '', version: '' });

  function set<K extends keyof NodeFormValues>(key: K, value: NodeFormValues[K]) {
    setValues((prev) => ({ ...prev, [key]: value }));
    setScript('');
  }

  useFormSeed(open, `${mode}:${node?.id ?? 0}`, () => {
    setDeployment(null);
    const base = defaultValues();
    setValues(isEdit && node
      ? { ...base, ...(node as unknown as Partial<NodeFormValues>), id: node.id }
      : base);
    setScript('');
  });

  useEffect(() => {
    if (!open || isEdit) return;
    const next = usedIds.reduce((top, id) => (id > top ? id : top), 0) + 1;
    const slot = firstFreeSlot(usedSlots);
    setValues((prev) => (prev.id === next && prev.natSlot === slot ? prev : { ...prev, id: next, natSlot: slot }));
  }, [open, isEdit, usedIds, usedSlots]);

  useEffect(() => {
    if (!open || isEdit) return;
    let alive = true;
    void (async () => {
      const msg = await HttpUtil.get<NetworkIdentity>('/panel/api/network/key', undefined, { silent: true });
      const seen = msg?.success ? msg.obj : undefined;
      if (!alive || !seen) return;
      if (seen.key) setValues((prev) => ({ ...prev, networkKey: seen.key as string }));
      setIdentity({ adminUuid: seen.adminUuid ?? '', adminTag: seen.adminTag ?? '', version: seen.version ?? '' });
    })();
    return () => { alive = false; };
  }, [open, isEdit]);

  useEffect(() => {
    if (!open) return;
    let alive = true;
    void (async () => {
      const msg = await HttpUtil.get<NamePools>('/panel/api/nodes/names', undefined, { silent: true });
      if (alive && msg?.success && msg.obj) setPools(msg.obj);
    })();
    return () => { alive = false; };
  }, [open]);

  const nameOptions = useMemo(() => {
    const pool = values.role === 'egress' ? pools.egress : pools.ingress;
    const held = new Set(taken.filter((name) => name !== node?.tag));
    const free = pool.filter((name) => !held.has(name)).sort((a, b) => a.localeCompare(b));
    const current = values.tag.trim();
    if (current && !free.includes(current)) free.unshift(current);
    return free.map((name) => ({ value: name, label: name }));
  }, [pools, values.role, values.tag, taken, node?.tag]);

  useEffect(() => {
    if (!open) return;
    const pool = values.role === 'egress' ? pools.egress : pools.ingress;
    if (pool.length === 0) return;
    if (values.tag && (isEdit || pool.includes(values.tag))) return;

    const held = new Set(taken.filter((name) => name !== node?.tag));
    const free = pool.filter((name) => !held.has(name));
    if (free.length > 0) set('tag', free[Math.floor(Math.random() * free.length)]);
  }, [open, isEdit, values.role, values.tag, pools, taken, node?.tag]);

  const isMobile = useCompactAdmin();

  const title = useMemo(
    () => (isEdit && isMobile ? (
      <span className="ms-title">
        <small>{t('pages.nodes.editNode', { defaultValue: 'Edit Node' })}</small>
        <span>{node?.tag || '—'}</span>
      </span>
    ) : isEdit ? (
      <span className="ef-title">
        {t('edit', { defaultValue: 'Edit' })}
        <Tag tone="success" className="ef-title__node">{node?.tag || '—'}</Tag>
        {t('pages.nodes.nodeWord', { defaultValue: 'node' })}
      </span>
    ) : t('pages.nodes.addNode')),
    [isEdit, isMobile, node?.tag, t],
  );

  const addressLabel = t("pages.nodes.authority", { defaultValue: "Domain clients dial" });
  const addressPlaceholder = "node.example.com";

  function buildPayload(v: NodeFormValues): Partial<NodeRecord> {
    const common = {
      uid: node?.uid,
      editBase: node?.editBase ?? editBase(),
      id: v.id || 0,
      tag: v.tag.trim(),
      role: v.role,
      port: v.port,
      dnsPrimary: v.dnsPrimary.trim(),
      dnsSecondary: v.dnsSecondary.trim(),
    };
    if (isEdit) return {
      ...common,
      address: v.address.trim(),
      ...(node?.address === v.address.trim() ? {} : { authority: v.address.trim() }),
    };
    return {
      ...common,
      uuid: v.uuid,
      address: v.address.trim(),
      authority: v.address.trim(),
      enable: v.enable,
      natSlot: v.natSlot,
    };
  }

  function validate(): NodeFormValues | null {
    const result = isEdit
      ? NodeEditSchema.safeParse(values)
      : NodeFormSchema.safeParse(values);
    if (!result.success) {
      message.error(t(result.error.issues[0]?.message ?? 'pages.nodes.toasts.fillRequired'));
      return null;
    }
    return { ...values, ...result.data };
  }

  function onGenerate() {
    const v = validate();
    if (!v) return;
    if (!identity.adminUuid || !identity.adminTag) {
      message.error(t("pages.nodes.toasts.noAdmin", {
        defaultValue: "The panel does not know which administrator it is running as yet",
      }));
      return;
    }

    setScript(installCommand(v, identity));
  }

  async function copyScript() {
    if (!script) return;
    const ok = await ClipboardManager.copyText(script);
    if (ok) message.success(t('copied'));
  }

  async function submit(ssh?: TrustedSSH) {
    if (submitting || readOnly) return;
    const v = validate();
    if (!v) return;
    setSubmitting(true);
    try {
      const msg = await save(buildPayload(v));
      if (!msg?.success) return;
      if (ssh) {
        const ref = (msg.obj as { created?: Deployment['ref'] } | null)?.created;
        if (ref?.uid && ref.editBase && ref.id > 0) {
          setDeployment({ ref, ssh, tag: v.tag, domain: v.address, port: v.port });
          return;
        }
        message.error(t('pages.nodes.ssh.reopen'));
      }
      onOpenChange(false);
    } finally {
      setSubmitting(false);
    }
  }

  function fromSaved(ssh?: TrustedSSH) {
    if (readOnly) return;
    if (!node?.uid || !node.editBase || !node.address || !node.port) {
      message.error(t('pages.nodes.ssh.reopen'));
      return;
    }
    if (ssh && (node.address !== values.address.trim() || node.port !== values.port || node.tag !== values.tag || node.role !== values.role ||
      (node.dnsPrimary ?? '') !== values.dnsPrimary || (node.dnsSecondary ?? '') !== values.dnsSecondary)) {
      message.error(t('pages.nodes.ssh.saveFirst'));
      return;
    }
    setDeployment({
      ref: { id: node.id, uid: node.uid, editBase: node.editBase },
      ssh, tag: node.tag || node.address, domain: node.address, port: node.port,
    });
  }

  if (deployment && open) {
    return <SSHInstallDialog target={deployment} blocked={reason} onClose={() => onOpenChange(false)} />;
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => { if (!o && !submitting) onOpenChange(false); }}
      title={title}
      width={720}
      autoHeight
      okText={t('save')}
      confirmLoading={submitting}
      okDisabled={readOnly}
      onOk={() => submit()}
      footer={isMobile ? (
        <div className="ms-actions">
          <Button disabled={submitting} onClick={() => onOpenChange(false)}>{t('cancel')}</Button>
          <Button variant="primary" disabled={readOnly} loading={submitting} onClick={() => submit()}>{t('save')}</Button>
        </div>
      ) : undefined}
    >
      <div className="node-form">
        {readOnly && <p role="status" className="ds-muted">{reason || t('pages.nodes.readOnly')}</p>}
        <div className="node-form-grid cols-2">
          <Field label={t('pages.nodes.tag')}>
            <Select
              value={values.tag}
              onChange={(v) => set('tag', String(v))}
              options={nameOptions}
            />
          </Field>
          <Field label={t('pages.nodes.role')}>
            <Select
              value={values.role}
              onChange={(v) => set('role', v as NodeFormValues['role'])}
              options={[
                { value: 'ingress', label: t('pages.nodes.roleIngress') },
                { value: 'egress', label: t('pages.nodes.roleEgress') },
              ]}
            />
          </Field>
        </div>

        <div className="node-form-grid cols-2 cols-dns">
          <Field label={t('pages.nodes.dnsPrimary', { defaultValue: 'DNS upstream, first' })}>
            <Input
              value={values.dnsPrimary}
              placeholder={t('pages.nodes.dnsInherit', { defaultValue: 'empty — use the network setting' })}
              onChange={(e) => set('dnsPrimary', e.target.value)}
            />
          </Field>
          <Field label={t('pages.nodes.dnsSecondary', { defaultValue: 'DNS upstream, second' })}>
            <Input
              value={values.dnsSecondary}
              placeholder={t('pages.nodes.dnsInherit', { defaultValue: 'empty — use the network setting' })}
              onChange={(e) => set('dnsSecondary', e.target.value)}
            />
          </Field>
        </div>
        <div className="node-form-grid cols-address">
          <Field label={addressLabel}>
            <Input
              value={values.address}
              placeholder={addressPlaceholder}
              onChange={(e) => set('address', e.target.value)}
            />
          </Field>
          <Field label={t('pages.nodes.port')}>
            <Input
              type="number"
              min={1}
              max={65535}
              value={values.port}
              onChange={(e) => set('port', Number(e.target.value) || 0)}
            />
          </Field>
        </div>

        <div className="deploy-row">
          {open && !readOnly && (!isEdit || !node?.online) && (
            <SSHHostCheck domain={values.address.trim()} busy={submitting}
              action={t(isEdit ? 'pages.nodes.ssh.proceed' : 'pages.nodes.ssh.create')}
              onReady={isEdit ? fromSaved : submit} />
          )}
          {isEdit ? (
            <Button disabled={readOnly} onClick={() => fromSaved()}>{t('pages.nodes.ssh.status')}</Button>
          ) : (
            <>
              <Button variant="primary" onClick={onGenerate}>{t('pages.nodes.generateDeploy')}</Button>
              {script && (
                <>
                  <div className="deploy-script">
                    <code className="deploy-script__text">{script}</code>
                    <TooltipProvider>
                      <Tooltip title={t('copy')}>
                        <Button size="sm" variant="text" icon={<CopyOutlined />} aria-label={t('copy')} onClick={copyScript} />
                      </Tooltip>
                    </TooltipProvider>
                  </div>
                </>
              )}
            </>
          )}
        </div>
      </div>
    </Dialog>
  );
}
