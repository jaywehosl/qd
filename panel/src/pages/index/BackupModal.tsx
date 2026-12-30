import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useQueryClient } from '@tanstack/react-query';
import dayjs from 'dayjs';
import { Alert, Button, Dialog, Select, toast } from '@/components/ds';
import { faultDetail, faultText, missingNodes, type NodeIssue } from '@/lib/notice';
import { DownloadOutlined, UploadOutlined } from '@ant-design/icons';
import { HttpUtil } from '@/utils';
import { markBackupDone } from '@/stores/notificationStore';
import NodeProblems from '@/components/NodeProblems';
import { readLocalToken } from '@/api/localToken';
import { saveOnPhone } from '@/lib/phone';
import { pickFile, saveBackup } from '@/lib/pickFile';
import type { RestoreResult } from '@/schemas/node';
import { DifferenceDetails, type Difference } from './DifferenceDetails';
import OperationHistory from './OperationHistory';
import MergePicker, { type MergeOptions } from './MergePicker';

type Stamp = { revision: number; digest: string };
type Change = { actor: string; device: string; action: string; at: number };
type Node = Stamp & { id: number; tag: string; online: boolean; mismatch?: boolean; pendingUntil?: number; lastError?: string; code?: string; change?: Change; restore?: RestoreResult };
type Status = { nodes: Node[]; local: Stamp | null; localInvalid?: boolean };
type Summary = { nodes: string[] | null; diff: Difference[] | null; local?: boolean };
type Preview = { check: string; clients: number; groups: number; nodes: string[]; missing: string[] | null; issues?: NodeIssue[] | null; before: number; after: number; details?: Summary[]; localInvalid?: boolean; canMerge?: boolean };
type Selection = Preview & { file: File; sum: string };
type Conflict = { conflict?: { reason: string; item?: string } };
type Receipt = {
  id: string;
  ref?: string;
  at?: number;
  target: Stamp;
  localError?: string;
  localCode?: string;
  issues?: NodeIssue[];
  nodes: { tag: string; id: number; state: 'unknown' | 'pending' | 'confirmed' | 'rolled_back' | 'not_applied'; deadline?: number; error?: string; code?: string; awaitRestart?: boolean; reason?: string; finished?: number; actual?: Stamp }[];
  missing?: string[];
};

const base = '/panel/api/server/';

async function checksum(file: Blob) {
  const digest = new Uint8Array(await crypto.subtle.digest('SHA-256', await file.arrayBuffer()));
  return Array.from(digest, (byte) => byte.toString(16).padStart(2, '0')).join('');
}

function upload(file: File, sum: string, check?: string, action = check ? 'restore' : 'preview', merge?: string, picks?: number[]) {
  const body = new FormData();
  body.append('db', file);
  body.append('sum', sum);
  body.append('action', action);
  if (check) body.append('check', check);
  if (merge && picks) {
    body.append('merge', merge);
    body.append('picks', JSON.stringify(picks));
  }
  return body;
}

export default function BackupModal({ open, onClose, operationRef }: { open: boolean; onClose: () => void; operationRef?: string }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState('');
  const [status, setStatus] = useState<Status>();
  const [history, setHistory] = useState(false);
  const [manual, setManual] = useState<{ value: string; stamp: Stamp }>();
  const [selection, setSelection] = useState<Selection>();
  const [comparison, setComparison] = useState<MergeOptions>();
  const [picks, setPicks] = useState<number[]>([]);
  const [draft, setDraft] = useState<Preview>();
  const [receipt, setReceipt] = useState<Receipt>();
  const [error, setError] = useState('');
  const [readError, setReadError] = useState('');
  const [clock, setClock] = useState(Date.now);
  const generation = useRef(0);
  const content = useRef<HTMLDivElement>(null);
  const visible = draft ?? selection;
  const choosing = !!comparison && !draft;

  useEffect(() => {
    const body = content.current?.parentElement;
    if (body && (error || !busy)) body.scrollTop = 0;
  }, [selection, comparison, draft, history, error, busy]);

  function resetChoice() {
    setComparison(undefined);
    setPicks([]);
    setDraft(undefined);
  }

  const refresh = useCallback(async (): Promise<Receipt | undefined> => {
    const current = ++generation.current;
    const res = await HttpUtil.get<Receipt>(base + 'restore', undefined, { silent: true });
    if (generation.current !== current) return;
    const result = res.success ? res.obj ?? undefined : undefined;
    if (res.success) {
      setReceipt(result);
      if (result?.nodes.some((n) => n.state === 'pending')) {
        setReadError('');
        return result;
      }
    } else setReadError(res.msg || t('somethingWentWrong'));
    const state = await HttpUtil.get<Status>(base + 'backup', undefined, { silent: true });
    if (generation.current !== current) return;
    if (!state.success || !state.obj) {
      setReadError(state.msg || t('somethingWentWrong'));
      return result;
    }
    if (res.success) setReadError('');
    setStatus(state.obj);
    return result;
  }, [t]);

  useEffect(() => {
    if (!open) return;
    setError('');
    setReadError('');
    setHistory(!!operationRef);
    setStatus(undefined);
    setManual(undefined);
    setReceipt(undefined);
    setSelection(undefined);
    resetChoice();
    if (!operationRef) void refresh();
    const active = generation;
    return () => { active.current++; };
  }, [open, refresh, operationRef]);

  const pending = receipt?.nodes.some((n) => n.state === 'pending');
  const restarting = receipt?.nodes.some((n) => n.awaitRestart);
  const unknown = receipt?.nodes.some((n) => n.state === 'unknown');
  const confirmed = !!receipt?.nodes.length && receipt.nodes.every((n) => n.state === 'confirmed');
  const reverted = !!receipt?.nodes.length && receipt.nodes.every((n) => n.state === 'rolled_back');
  const deadline = Math.min(...(receipt?.nodes.filter((n) => n.state === 'pending').map((n) => n.deadline || Infinity) ?? []));
  const remaining = Math.max(0, Math.ceil((deadline - clock) / 1000));
  const canConfirm = pending && remaining > 0 && receipt?.nodes.every((n) => n.state === 'confirmed' || (n.state === 'pending' && n.deadline));
  const live = (status?.nodes ?? []).filter((n) => n.online && n.digest && !n.mismatch && !n.pendingUntil);
  const options: { value: string; label: string; stamp: Stamp; change?: Change }[] = live.map((n) => ({
    value: String(n.id), label: n.tag, stamp: n, change: n.change,
  }));
  if (status?.local) options.unshift({ value: 'local', label: t('pages.index.localBackup'), stamp: status.local });
  const offline = status?.nodes.filter((n) => !n.online || n.mismatch || n.pendingUntil || !n.digest) ?? [];
  const differs = options.some((opt) => opt.stamp.revision !== options[0].stamp.revision || opt.stamp.digest !== options[0].stamp.digest);
  const selected = manual ? options.find((opt) => opt.value === manual.value &&
    opt.stamp.revision === manual.stamp.revision && opt.stamp.digest === manual.stamp.digest)
    : !offline.length && !differs ? options[0] : undefined;
  const source = selected?.value ?? '';
  const watching = pending || restarting || unknown || !!readError;

  useEffect(() => {
    if (!open || !pending) return;
    setClock(Date.now());
    const timer = window.setInterval(() => setClock(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [open, pending]);

  useEffect(() => {
    if (!open || history || !watching || busy || selection) return;
    let active = true;
    let running = false;
    const poll = async () => {
      if (running || document.hidden) return;
      running = true;
      window.clearTimeout(timer);
      try {
        await refresh();
      } finally {
        running = false;
        if (active) timer = window.setTimeout(poll, 5000);
      }
    };
    let timer = window.setTimeout(poll, 5000);
    document.addEventListener('visibilitychange', poll);
    window.addEventListener('online', poll);
    return () => {
      active = false;
      window.clearTimeout(timer);
      document.removeEventListener('visibilitychange', poll);
      window.removeEventListener('online', poll);
    };
  }, [open, history, watching, busy, refresh, selection]);

  async function run(task: string, action: () => Promise<unknown>) {
    if (busy) return;
    generation.current++;
    setBusy(task);
    setError('');
    try {
      await action();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy('');
    }
  }

  async function readSource() {
    if (!selected) throw new Error(t('pages.index.backupSource'));
    const params = new URLSearchParams({ source, digest: selected.stamp.digest, revision: String(selected.stamp.revision) });
    const res = await fetch(base + 'getDb?' + params, { headers: { 'X-QD-Token': readLocalToken() || '' } });
    if (!res.ok) throw new Error(faultText(res.headers.get('X-QD-Code'), t, (await res.text()) || t('pages.index.exportDatabaseError')));
    if (res.headers.get('Content-Type') !== 'application/octet-stream') throw new Error(t('pages.index.exportDatabaseError'));
    const blob = await res.blob();
    const digest = res.headers.get('X-QD-SHA256');
    if (!digest || blob.size < 512 || (await blob.slice(0, 16).text()) !== 'SQLite format 3\0' ||
        await checksum(blob) !== digest) throw new Error(faultDetail('A304', t, t('pages.index.invalidBackup')));
    return { blob, digest };
  }

  async function download() {
    const { blob, digest } = await readSource();
    const native = await saveBackup(blob, digest);
    if (native) {
      markBackupDone();
      toast.success(t('pages.index.backupSaved', { name: native }));
      return;
    }
    const name = 'qd-network-' + dayjs().format('YYYY-MM-DD_HH-mm-ss') + '.db';
    if (saveOnPhone(name, blob, markBackupDone)) return;
    const link = document.createElement('a');
    const url = URL.createObjectURL(blob);
    link.href = url;
    link.download = name;
    document.body.append(link);
    link.click();
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 30000);
    markBackupDone();
  }

  async function preview(file: File) {
    if (file.size < 512 || file.size > 256 * 1024 * 1024 ||
        (await file.slice(0, 16).text()) !== 'SQLite format 3\0') throw new Error(t('pages.index.invalidBackup'));
    const sum = await checksum(file);
    const res = await HttpUtil.post<Preview>(base + 'importDB', upload(file, sum), { silent: true });
    if (!res.success || !res.obj?.check) throw new Error(res.msg || t('pages.index.importDatabaseError'));
    setSelection({ ...res.obj, file, sum });
  }

  function failure(msg: string, result: Conflict | null) {
    if (result?.conflict) {
      const detail = t('pages.index.merge.issue.' + result.conflict.reason, { name: result.conflict.item || '', defaultValue: '' });
      return new Error(detail ? faultDetail('A311', t, detail) : msg);
    }
    return new Error(msg || t('pages.index.importDatabaseError'));
  }

  async function choose() {
    if (!selection?.canMerge) return;
    const { file, sum, check } = selection;
    const res = await HttpUtil.post<MergeOptions & Conflict>(base + 'importDB', upload(file, sum, check, 'choices'), { silent: true });
    if (!res.success || !res.obj?.merge) throw failure(res.msg, res.obj);
    setComparison(res.obj);
  }

  async function review() {
    if (!selection || !comparison || !picks.length) return;
    const body = upload(selection.file, selection.sum, undefined, 'preview', comparison.merge, picks);
    const res = await HttpUtil.post<Preview & Conflict>(base + 'importDB', body, { silent: true });
    if (!res.success || !res.obj?.check) throw failure(res.msg, res.obj);
    setDraft(res.obj);
  }

  function back() {
    setError('');
    if (draft) setDraft(undefined);
    else if (comparison) resetChoice();
    else setSelection(undefined);
  }

  async function apply() {
    if (!selection || !visible || choosing) return;
    const body = upload(selection.file, selection.sum, visible.check, 'restore', comparison?.merge, picks);
    const res = await HttpUtil.post<Receipt & Conflict>(base + 'importDB', body, { silent: true });
    resetChoice();
    setSelection(undefined);
    if (!res.success || !res.obj?.id) {
      await refresh();
      throw failure(res.msg, res.obj);
    }
    setReceipt(res.obj);
  }

  async function decide(action: 'confirm' | 'rollback') {
    const res = await HttpUtil.post<Receipt>(base + 'restore', { id: receipt?.id, action }, { silent: true });
    const received = res.success && res.obj?.id === receipt?.id ? res.obj : null;
    let result: Receipt;
    if (received) {
      result = received;
      setReceipt(received);
    } else {
      const observed = await refresh();
      const expected = action === 'confirm' ? 'confirmed' : 'rolled_back';
      if (!observed?.nodes.length || observed.id !== receipt?.id || !observed.nodes.every((n) => n.state === expected)) {
        throw new Error(res.msg || t('pages.index.importDatabaseError'));
      }
      result = observed;
    }
    if (action === 'confirm' && !result.localError && result.nodes.length && result.nodes.every((n) => n.state === 'confirmed' && !n.awaitRestart)) {
      toast.success(t('pages.index.importDatabaseSuccess'));
    }
    void client.invalidateQueries();
    if (received) await refresh();
  }

  return (
    <Dialog
      open={open}
      title={t(history ? 'pages.index.operations' : choosing ? 'pages.index.merge.title' : draft ? 'pages.index.merge.review' : 'pages.index.backupTitle')}
      width={selection ? 'min(94vw, 600px)' : undefined}
      onOpenChange={(v) => { if (!v && !busy) onClose(); }}
      hideClose={!!busy}
      footer={selection && (
        <div className="backup-actions merge-actions">
          <Button variant="text" disabled={!!busy} onClick={back}>{t(comparison ? 'pages.index.merge.back' : 'cancel')}</Button>
          {choosing ? (
            <Button variant="primary" loading={busy === 'review'} disabled={!!busy || !picks.length} onClick={() => void run('review', review)}>
              {t('pages.index.merge.reviewCount', { count: picks.length })}
            </Button>
          ) : (
            <>
              {visible?.canMerge && (
                <Button variant="primary" disabled={!!busy} loading={busy === 'choices'} onClick={() => void run('choices', choose)}>
                  {t('pages.index.merge.title')}
                </Button>
              )}
              <Button variant={visible?.canMerge ? 'text' : 'primary'} danger disabled={!!busy} loading={busy === 'apply'} onClick={() => void run('apply', apply)}>
                {t(draft ? 'pages.index.merge.apply' : visible?.canMerge ? 'pages.index.merge.replace' : 'pages.index.importDatabase')}
              </Button>
            </>
          )}
        </div>
      )}
    >
      <div className="backup-list" ref={content}>
        {(error || readError) && <Alert tone="error" title={t('pages.index.backupFailed')} description={<span className="backup-detail">{error || readError}</span>} />}
        {(selection ? selection.localInvalid : status?.localInvalid) && <Alert tone="warning" title={t('pages.index.localInvalid')} description={selection ? t('pages.index.localReplace') : undefined} />}
        {history ? <OperationHistory focus={operationRef} onBack={() => { setHistory(false); void refresh(); }} /> : choosing && selection ? (
          <MergePicker source={selection.file.name} comparison={comparison} selected={picks} disabled={!!busy}
            onChange={(next) => { setPicks(next); setError(''); }} />
        ) : selection && visible ? (
          <>
            <div className="backup-item">
              <div className="backup-meta">
                <div className="backup-title">{selection.file.name}</div>
                <p>{t(draft ? 'pages.index.merge.summary' : 'pages.index.backupPreview', { clients: visible.clients, groups: visible.groups, before: visible.before, after: visible.after, count: picks.length })}</p>
                {!visible.details?.length && <p className="backup-detail">{visible.nodes.join(', ')}</p>}
              </div>
            </div>
            {visible.canMerge && <p>{t('pages.index.merge.offer')}</p>}
            {visible.details?.map((row, i) => (
              <div className="backup-detail" key={i}>
                  <strong>{[...(row.nodes ?? []), ...(row.local ? [t('pages.index.localBackup')] : [])].join(', ')}</strong>
                {row.diff?.length ? row.diff.map((d) => (
                  <DifferenceDetails key={d.area} diff={d} />
                )) : <p>{t('pages.index.noDiff')}</p>}
              </div>
            ))}
            {!!visible.missing?.length && <Alert tone="warning" title={t('pages.nodes.partialTitle')} description={<div className="backup-detail">{missingNodes(visible, t).join('\n')}</div>} />}
            <p>{t('pages.index.confirmRestore')}</p>
          </>
        ) : (
          <>
            {receipt && (
              <Alert
                tone={confirmed && !restarting && !receipt.missing?.length && !receipt.localError ? 'success' : 'warning'}
                title={confirmed ? t('pages.index.confirmed') : reverted ? t('pages.index.rolledBack') : pending ? t('pages.index.pendingRestore') : t('pages.index.checkNodes')}
                description={(
                  <div className="backup-detail">
                    {!!receipt.at && <p>{t('pages.index.restoreOwn')} · {dayjs(receipt.at).format('DD.MM.YYYY HH:mm')}</p>}
                    {receipt.nodes.map((n) => (
                      <p key={n.id}>
                        {n.tag} · {t('pages.index.receipt.' + n.state)}
                        {n.state === 'rolled_back' && n.actual?.digest && ' · r' + n.actual.revision}
                        {n.reason && ' · ' + t('pages.index.restoreReason.' + n.reason)}
                        {!!n.finished && ' · ' + dayjs(n.finished).format('HH:mm:ss')}
                        {n.awaitRestart && ' · ' + t('pages.index.restoreWait')}
                        {n.error && ' — ' + faultText(n.code, t, n.error)}
                      </p>
                    ))}
                    {!!receipt.missing?.length && <p className="backup-detail">{t('pages.index.skipped')} {missingNodes(receipt, t).join('\n')}</p>}
                    {receipt.localError && <p>{t('pages.index.localBackup')} — {faultText(receipt.localCode, t, receipt.localError)}</p>}
                    {pending && Number.isFinite(deadline) && (
                      <p>{remaining > 0 ? t('pages.index.confirmBy', { time: dayjs(deadline).format('HH:mm:ss'), seconds: remaining })
                        : t('pages.index.checkDeadline')}</p>
                    )}
                  </div>
                )}
              />
            )}
            {pending && (
              <div className="backup-actions">
                <Button disabled={!!busy} onClick={() => void run('rollback', () => decide('rollback'))}>{t('pages.index.rollback')}</Button>
                <Button variant="primary" disabled={!canConfirm || !!busy} loading={busy === 'confirm'} onClick={() => void run('confirm', () => decide('confirm'))}>{t('confirm')}</Button>
              </div>
            )}
            {!pending && (
              <>
                {status?.nodes.map((n) => n.online && n.restore && (!receipt || n.restore.ref !== receipt.ref) && (
                  <p key={n.id} className="backup-detail">
                    {n.tag} · {dayjs(n.restore.at).format('DD.MM.YYYY HH:mm')} · {n.restore.actor} · {t('pages.index.receipt.' + n.restore.state)}
                  </p>
                ))}
                {!!offline.length && <Alert tone="warning" title={t('pages.index.unavailable')} description={
                  <NodeProblems items={offline.map((n) => ({
                    name: n.tag || String(n.id),
                    reason: faultText(n.code, t, n.lastError) || (n.online && !n.digest ? t('pages.index.updateServer') : ''),
                  }))} />
                } />}
                {differs && <Alert tone="warning" title={t('pages.index.differentCopies')} />}
                {(differs || !!offline.length || !!manual) && !!options.length && (
                  <div className="backup-source">
                    <Select
                      value={source}
                      onChange={(value) => setManual(options.find((opt) => opt.value === value))}
                      disabled={!!busy}
                      placeholder={t('pages.index.backupSource')}
                      options={options.map((opt) => ({ value: opt.value, label: opt.label + ' · ' + opt.stamp.revision + ' · ' + opt.stamp.digest.slice(0, 8) }))}
                    />
                    {selected?.change && (
                      <p className="backup-detail">
                        {t('pages.index.lastChange', {
                          actor: selected.change.actor,
                          device: selected.change.device.slice(0, 8),
                          area: t('pages.index.areas.' + (selected.change.action.startsWith('network.') ? 'settings' : selected.change.action.split('.')[0])),
                          time: dayjs(selected.change.at).format('DD.MM.YYYY HH:mm'),
                        })}
                      </p>
                    )}
                    {differs && !!live.length && (
                      <Button disabled={!selected || !!busy} loading={busy === 'compare'}
                        onClick={() => void run('compare', async () => {
                          if (selected) await preview(new File([(await readSource()).blob], selected.label + ' · ' + selected.stamp.revision));
                        })}>
                        {t('pages.index.compareSource')}
                      </Button>
                    )}
                  </div>
                )}
                <div className="backup-item">
                  <div className="backup-meta">
                    <div className="backup-title">{t('pages.index.exportDatabase')}</div>
                    <div className="backup-description">{t('pages.index.exportDatabaseDesc')}</div>
                  </div>
                  <Button variant="primary" aria-label={t('pages.index.exportDatabase')} disabled={!!busy || !selected} loading={busy === 'export'} onClick={() => void run('export', download)} icon={<DownloadOutlined />} />
                </div>
                <div className="backup-item">
                  <div className="backup-meta">
                    <div className="backup-title">{t('pages.index.importDatabase')}</div>
                    <div className="backup-description">{t('pages.index.importDatabaseDesc')}</div>
                  </div>
                  <Button
                    variant="primary" aria-label={t('pages.index.importDatabase')} loading={busy === 'select'}
                    disabled={!!busy || !live.length}
                    onClick={() => void run('select', async () => {
                      const file = await pickFile('db', input.current);
                      if (file) await preview(file);
                    })}
                    icon={<UploadOutlined />}
                  />
                </div>
                <input ref={input} hidden type="file" accept=".db" onChange={(e) => {
                  const file = e.target.files?.[0];
                  e.target.value = '';
                  if (file) void run('select', () => preview(file));
                }} />
              </>
            )}
            <div className="backup-actions">
              {!pending && (
                <Button disabled={!!busy} onClick={() => setHistory(true)}>{t('pages.index.operations')}</Button>
              )}
              <Button variant="text" disabled={!!busy} loading={busy === 'refresh'} onClick={() => void run('refresh', refresh)}>
                {status || receipt || error || readError ? t('refresh') : t('loading')}
              </Button>
            </div>
          </>
        )}
      </div>
    </Dialog>
  );
}
