import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Dialog, Field, Select, Switch } from '@/components/ds';
import { useMetricsPanel } from '@/layouts/MetricsPanelContext';
import { faultText } from '@/lib/notice';
import { DifferenceDetails, type Difference } from '@/pages/index/DifferenceDetails';
import type { NodeRecord } from '@/schemas/node';
import { HttpUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';

interface Preview {
  check: string;
  source: string;
  target: string;
  from: number;
  to: number;
  sourceDigest: string;
  targetDigest: string;
  diverged: boolean;
  diff: Difference[] | null;
}

interface Props {
  target: NodeRecord;
  nodes: NodeRecord[];
  onClose: () => void;
  onApplied: () => void;
}

const endpoint = '/panel/api/server/sync';

function candidates(nodes: NodeRecord[], target: NodeRecord) {
  return nodes.filter((n) => n.id !== target.id && n.uid && n.online && !n.mismatch && !n.pendingUntil &&
    n.digest && n.network === target.network && (n.revision ?? 0) > (target.revision ?? 0))
    .sort((a, b) => (b.revision ?? 0) - (a.revision ?? 0) || Number(!!a.busy) - Number(!!b.busy) || a.id - b.id);
}

function current(nodes: NodeRecord[], saved: NodeRecord) {
  return nodes.some((n) => n.id === saved.id && n.uid === saved.uid && n.address === saved.address &&
    n.network === saved.network && n.port === saved.port && n.online && !n.pendingUntil && !n.busy &&
    n.digest === saved.digest && n.revision === saved.revision && !!n.mismatch === !!saved.mismatch &&
    n.observedUID === saved.observedUID && !!n.joining === !!saved.joining &&
    !!n.restoreSplit === !!saved.restoreSplit);
}

export default function NodeSyncDialog({ target, nodes, onClose, onApplied }: Props) {
  const { t } = useTranslation();
  const { setBackupOpen } = useMetricsPanel();
  const [choices] = useState(() => candidates(nodes, target));
  const split = target.restoreSplit || choices.some((n) => n.restoreSplit);
  const [source, setSource] = useState<NodeRecord | undefined>(() => {
    const first = choices[0];
    return split || (target.mismatch && choices.length > 1) || first?.busy ||
      choices.some((n) => n.revision === first.revision && n.digest !== first.digest) ? undefined : first;
  });
  const [preview, setPreview] = useState<Preview>();
  const [failure, setFailure] = useState('');
  const [saving, setSaving] = useState(false);
  const [approved, setApproved] = useState('');
  const started = useRef(false);
  const sameRevision = !target.mismatch && nodes.some((n) => n.online && n.id !== target.id && !n.mismatch &&
    !n.pendingUntil && n.network === target.network && n.revision === target.revision && n.digest && n.digest !== target.digest);
  const replace = !!preview?.diverged && approved === preview.check;
  const valid = !nodes.some((n) => n.membershipPending || n.code === 'A113') &&
    current(nodes, target) && (!source || current(nodes, source));

  function label(n: NodeRecord) {
    const outcome = n.restoreSplit && n.restore ? t('pages.index.receipt.' + n.restore.state) : '';
    return [n.tag || n.address || n.id, 'r' + (n.revision ?? 0), outcome, n.digest?.slice(0, 8),
      n.change?.actor, n.change?.device?.slice(0, 8)].filter(Boolean).join(' · ');
  }

  useEffect(() => {
    setApproved('');
    setPreview(undefined);
    if (!source || !valid) return;
    const controller = new AbortController();
    const { signal } = controller;
    setFailure('');
    void HttpUtil.post<Preview>(endpoint, {
      nodeId: target.id, targetUID: target.uid, source: source.id, sourceUID: source.uid,
    }, { silent: true, signal }).then((res) => {
      if (signal.aborted) return;
      const info = res.obj;
      if (!res.success || !info?.check) {
        setFailure(faultText(res.code, t, res.msg || t('somethingWentWrong')));
      } else if (info.sourceDigest !== source.digest || info.targetDigest !== target.digest ||
                 info.to !== source.revision || info.from !== target.revision) {
        setFailure(faultText('A306', t));
      } else {
        setPreview(info);
      }
    });
    return () => controller.abort();
  }, [source, target, valid, t]);

  async function apply() {
    if (!valid || !source || !preview || (preview.diverged && !replace) || started.current) return;
    started.current = true;
    setSaving(true);
    try {
      const result = await HttpUtil.post(endpoint, {
        nodeId: target.id, targetUID: target.uid, source: source.id, sourceUID: source.uid, check: preview.check,
        replaceDiverged: replace,
      }, { silent: true });
      if (result.success) {
        getMessage().success(t('pages.nodes.syncDone'));
        onApplied();
      } else {
        setPreview(undefined);
        setFailure(faultText(result.code, t, result.msg || faultText('A309', t)));
      }
    } finally {
      started.current = false;
      setSaving(false);
    }
  }

  return (
    <Dialog
      open
      title={t('pages.nodes.syncConfirmTitle', { tag: target.tag })}
      onOpenChange={(open) => { if (!open && !started.current) onClose(); }}
      footer={(
        <div className="ms-actions">
          <Button disabled={saving} onClick={onClose}>{t('cancel')}</Button>
          {!!choices.length && (
            <Button variant="primary" danger={!!preview?.diverged} loading={saving}
              disabled={!valid || !preview || !!failure || (preview.diverged && !replace)} onClick={apply}>
              {t(preview?.diverged ? 'pages.nodes.replaceCopy' : 'pages.nodes.sync')}
            </Button>
          )}
        </div>
      )}
    >
      <div className="mf node-sync">
        <p className="backup-detail">{label(target)}</p>
        {split && valid && <Alert tone="warning" title={t('adminSearch.splitRestore')} />}
        {choices.length > 0 && (
          <Field label={t('pages.index.backupSource')} htmlFor="sync-source">
            <Select
              id="sync-source"
              placeholder={t('adminSearch.chooseSource')}
              options={[
                ...(!source ? [{ value: '', label: t('adminSearch.chooseSource'), disabled: true }] : []),
                ...choices.map((n) => ({ value: n.uid!, label: label(n), disabled: !current(nodes, n) })),
              ]}
              value={source?.uid ?? ''}
              disabled={saving}
              onChange={(uid) => {
                if (!uid || uid === source?.uid) return;
                setPreview(undefined);
                setFailure('');
                setSource(choices.find((n) => n.uid === uid));
              }}
            />
          </Field>
        )}
        {!saving && !valid ? (
          <Alert tone="warning" title={faultText('A306', t)} />
        ) : !choices.some((n) => current(nodes, n)) ? (
          <Alert tone="warning" title={t(target.joining ? 'faults.A110' : sameRevision ? 'pages.nodes.sameRevision' : 'adminSearch.noSource')} />
        ) : failure ? (
          <Alert tone="warning" title={failure} />
        ) : !source ? (
          !split && <Alert tone="warning" title={t(target.mismatch || choices[0].busy ? 'adminSearch.chooseSource' : 'adminSearch.splitSources')} />
        ) : preview ? (
          <>
            <p>{t('pages.nodes.syncConfirmContent', { ...preview })}</p>
            {preview.diverged && <Alert tone="warning" title={t('pages.nodes.unverifiedHistory', { ...preview })} />}
            {target.mismatch && <Alert tone="warning" title={t('adminSearch.initialSync', { node: target.tag || target.id })} />}
            <div className="backup-detail">
              {preview.diff?.map((diff) => <DifferenceDetails key={diff.area} diff={diff} />)}
            </div>
            {preview.diverged && (
              <div className="ssh-choice">
                <Switch id="replace-diverged" checked={replace} disabled={saving} onChange={(v) => setApproved(v ? preview.check : '')} />
                <label htmlFor="replace-diverged">{t('pages.nodes.confirmReplacement', { ...preview })}</label>
              </div>
            )}
          </>
        ) : <p role="status">{t('loading')}</p>}
        <Button variant="text" disabled={saving} onClick={() => { onClose(); setBackupOpen(true); }}>
          {t(sameRevision || preview?.diverged ? 'pages.nodes.compareCopies' : 'pages.index.backupTitle')}
        </Button>
      </div>
    </Dialog>
  );
}
