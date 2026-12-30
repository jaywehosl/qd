import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Field, Input } from '@/components/ds';
import { faultText } from '@/lib/notice';
import { HttpUtil } from '@/utils';

type HostKey = {
  canSave: boolean;
  stored: boolean;
  address: string;
  algorithm: string;
  fingerprint: string;
  saved: string;
};

export type TrustedSSH = Pick<HostKey, 'address' | 'fingerprint' | 'canSave' | 'stored'> & { host: string; port: number };
type CheckProps = { domain: string; action?: string; onReady?: (target: TrustedSSH) => void; busy?: boolean; first?: boolean };

export function Verification({ domain, action, onReady, busy: saving, first }: CheckProps) {
  const { t } = useTranslation();
  const [host, setHost] = useState(domain);
  const [port, setPort] = useState('22');
  const [result, setResult] = useState<HostKey | null>(null);
  const [replacement, setReplacement] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);

  function reset() {
    setResult(null);
    setReplacement('');
    setError('');
  }

  async function check(accepted?: HostKey) {
    if (busy) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(true);
    reset();
    const msg = await HttpUtil.post<HostKey>(first ? '/client/api/ssh/verify' : '/panel/api/nodes/ssh/verify', {
      host: host.trim(), port: Number(port), confirm: accepted?.fingerprint, previous: accepted?.saved,
    }, { silent: true, signal: controller.signal, timeout: 13000 });
    if (controller.signal.aborted) return;
    setBusy(false);
    if (msg.success && msg.obj?.fingerprint) setResult(msg.obj);
    else setError(faultText(msg.code || 'A402', t));
  }

  return (
    <div className="ssh-verify" aria-busy={busy}>
      <div className="ssh-verify__address">
        <Field label={t('pages.nodes.ssh.host')}>
          <Input value={host} disabled={busy} placeholder="host.example.com" autoCapitalize="none" spellCheck={false}
            onChange={(e) => { setHost(e.target.value); reset(); }} />
        </Field>
        <Field label={t('pages.nodes.ssh.port')}>
          <Input value={port} disabled={busy} type="number" min={1} max={65535}
            onChange={(e) => { setPort(e.target.value); reset(); }} />
        </Field>
      </div>
      <span>{t('pages.nodes.ssh.help')}</span>
      <Button loading={busy} disabled={!host.trim() || !port} onClick={() => check()}>{t('pages.nodes.ssh.check')}</Button>
      {error && <span role="alert">{error}</span>}
      {result && (
        <div className="ssh-verify__result" aria-live="polite">
          <strong>{result.address} · {result.algorithm}</strong>
          <code>{result.fingerprint}</code>
          {result.saved === result.fingerprint ? (
            <>
              <span>{t('pages.nodes.ssh.trusted')}</span>
              {onReady && <Button variant="primary" loading={saving} onClick={() => onReady({
                host: host.trim(), port: Number(port), fingerprint: result.fingerprint, address: result.address,
                canSave: result.canSave, stored: result.stored,
              })}>{action}</Button>}
            </>
          ) : result.saved ? (
            <>
              <strong role="alert">{t('pages.nodes.ssh.changed')}</strong>
              <span>{t('pages.nodes.ssh.saved')}</span>
              <code>{result.saved}</code>
              <Field label={t('pages.nodes.ssh.replacement')}>
                <Input value={replacement} placeholder="SHA256:…" autoCapitalize="none" spellCheck={false}
                  onChange={(e) => setReplacement(e.target.value)} />
              </Field>
              <Button disabled={replacement.trim() !== result.fingerprint} onClick={() => check(result)}>
                {t('pages.nodes.ssh.replace')}
              </Button>
            </>
          ) : (
            <>
              <span>{t('pages.nodes.ssh.compare')}</span>
              <Button onClick={() => check(result)}>{t('pages.nodes.ssh.confirm')}</Button>
            </>
          )}
        </div>
      )}
    </div>
  );
}

export default function SSHHostCheck(props: CheckProps) {
  const { t } = useTranslation();
  const [expanded, setExpanded] = useState(false);
  return (
    <>
      <Button aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{t('pages.nodes.ssh.title')}</Button>
      {expanded && <Verification key={props.domain} {...props} />}
    </>
  );
}
