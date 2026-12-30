import { useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Dialog, Field, Input, Select, Switch, Textarea } from '@/components/ds';
import { readLocalToken } from '@/api/localToken';
import { keys } from '@/api/queryKeys';
import { faultText } from '@/lib/notice';
import type { TrustedSSH } from './SSHHostCheck';

export type Deployment = {
  ref: { id: number; uid: string; editBase: string };
  tag: string;
  domain: string;
  port: number;
  ssh?: TrustedSSH;
  first?: { admin: string; group: string };
  receipt?: string;
};

type Result = 'none' | 'unknown' | 'joining' | 'active' | 'removed' | 'first';

export default function SSHInstallDialog({ target, blocked, onClose, onDone }: { target: Deployment; blocked?: string; onClose: () => void; onDone?: () => void }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const user = useRef<HTMLInputElement>(null);
  const password = useRef<HTMLInputElement>(null);
  const key = useRef<HTMLTextAreaElement>(null);
  const [method, setMethod] = useState(target.ssh?.stored && target.ssh.canSave ? 'stored' : 'password');
  const [remember, setRemember] = useState(false);
  const [confirmation, setConfirmation] = useState('');
  const [busy, setBusy] = useState('');
  const [result, setResult] = useState<Result | ''>('');
  const [error, setError] = useState('');
  const { ssh, ref } = target;
  const removal = !!target.receipt;
  const saved = method === 'stored';
  const first = target.first;
  const form = ssh && !result;
  const useKey = method === 'key';

  async function send(action: 'install' | 'status') {
    if (busy || (action === 'install' && blocked) || (removal && confirmation !== target.domain)) return;
    const install = action === 'install';
    if (install && !saved && (!user.current?.value.trim() || !(useKey ? key.current?.value.trim() : password.current?.value))) {
      setError(t('pages.nodes.ssh.missing'));
      return;
    }
    const body = JSON.stringify(install ? {
      ...ref, host: ssh?.host, port: ssh?.port, fingerprint: ssh?.fingerprint, user: user.current?.value.trim(),
      password: password.current?.value, privateKey: useKey ? key.current?.value : undefined,
      remember: !saved && remember, useSaved: saved, receipt: target.receipt, ...first,
      domain: removal ? confirmation : target.domain, qdPort: target.port, tag: target.tag,
    } : ref);
    if (password.current) password.current.value = '';
    if (key.current) key.current.value = '';
    setBusy(action);
    setError('');
    try {
      const base = first ? '/client/api/ssh/' : '/panel/api/nodes/ssh/';
      const response = await fetch(base + (removal ? 'remove' : action), {
        method: 'POST', cache: 'no-store', redirect: 'error',
        headers: { 'Content-Type': 'application/json', 'X-QD-Token': readLocalToken() || '' },
        body,
      });
      const msg = await response.json();
      if (!msg?.success) {
        const code = msg?.code || (removal ? 'A422' : 'A412');
        setError(faultText(code, t, t(removal ? 'faults.A422' : 'faults.A412')));
        if (install && !['A405', 'A406', 'A409', 'A420'].includes(code)) setResult('unknown');
      } else {
        const state = msg.obj?.state;
        setResult(['joining', 'active', 'unknown', 'none', 'removed', 'first'].includes(state) ? state : 'unknown');
        if (state === 'removed' || state === 'first') onDone?.();
      }
    } catch {
      setError(faultText(removal ? 'A422' : 'A412', t));
      setResult('unknown');
    } finally {
      setBusy('');
      if (!first) void client.invalidateQueries({ queryKey: keys.nodes.root() });
    }
  }

  return (
    <Dialog open title={t(removal ? 'pages.nodes.ssh.removeTitle' : 'pages.nodes.ssh.installTitle')} onOpenChange={(open) => { if (!open && !busy) onClose(); }}
      width={560} autoHeight hideClose={!!busy} confirmLoading={!!busy}
      footer={(
        <div className="ms-actions">
          <Button disabled={!!busy} onClick={onClose}>{t('close')}</Button>
          {form ? (
            <Button variant="primary" disabled={!!blocked || (removal && confirmation !== target.domain)} loading={!!busy} onClick={() => send('install')}>
              {t(removal ? 'pages.nodes.ssh.remove' : 'pages.nodes.ssh.install')}
            </Button>
          ) : !removal && !first && (
            <Button variant="primary" loading={!!busy} onClick={() => send('status')}>{t('pages.nodes.ssh.checkQD')}</Button>
          )}
        </div>
      )}>
      <div className="ssh-verify__result">
        <strong>{target.tag} · {target.domain}:{target.port}</strong>
        {form && blocked && !busy && <span role="alert">{blocked}</span>}
        {ssh && <><span>SSH · {ssh.address}</span><code>{ssh.fingerprint}</code></>}
        {form && !busy && (
          <>
            <span>{t(removal ? 'pages.nodes.ssh.removeScope' : 'pages.nodes.ssh.scope')}</span>
            <div className="node-form-grid">
              {!saved && <Field htmlFor="ssh-user" label={t('pages.nodes.ssh.user')}>
                <Input ref={user} id="ssh-user" defaultValue="root" autoComplete="off" autoCapitalize="none" spellCheck={false} />
              </Field>}
              <Field label={t('pages.nodes.ssh.method')}>
                <Select value={method} onChange={(v) => setMethod(String(v))} options={[
                  ...(ssh.stored && ssh.canSave ? [{ value: 'stored', label: t('pages.nodes.ssh.useSaved') }] : []),
                  { value: 'password', label: t('pages.nodes.ssh.password') },
                  { value: 'key', label: t('pages.nodes.ssh.key') },
                ]} />
              </Field>
            </div>
            {useKey && (
              <Field htmlFor="ssh-key" label={t('pages.nodes.ssh.key')}>
                <Textarea id="ssh-key" ref={key} spellCheck={false} rows={4} autoCapitalize="none" autoComplete="off" />
              </Field>
            )}
            {!saved && <Field htmlFor="ssh-pass" label={t(useKey ? 'pages.nodes.ssh.passphrase' : 'pages.nodes.ssh.password')}>
              <Input key={method} id="ssh-pass" type="password" ref={password} autoComplete="new-password" />
            </Field>}
            {!saved && ssh.canSave && !removal && <div className="ssh-choice">
              <Switch id="ssh-save" checked={remember} onChange={setRemember} />
              <label htmlFor="ssh-save">{t(ssh.stored ? 'pages.nodes.ssh.overwrite' : 'pages.nodes.ssh.remember')}</label>
            </div>}
            <span>{t('pages.nodes.ssh.once')}</span>
            {removal && <Field htmlFor="ssh-confirm" label={t('pages.nodes.ssh.typeDomain', { domain: target.domain })}>
              <Input id="ssh-confirm" autoComplete="off" autoCapitalize="none" spellCheck={false} value={confirmation}
                onChange={(e) => setConfirmation(e.target.value)} />
            </Field>}
          </>
        )}
        <div aria-live="polite">
          {busy ? t(removal ? 'pages.nodes.ssh.removing' : busy === 'install' ? 'pages.nodes.ssh.installing' : 'pages.nodes.ssh.checking')
            : error ? <span role="alert">{error}</span> : result ? t('pages.nodes.ssh.' + result) : !ssh && t('pages.nodes.ssh.statusHelp')}
        </div>
      </div>
    </Dialog>
  );
}
