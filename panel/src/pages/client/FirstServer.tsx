import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Dialog, Field, Input } from '@/components/ds';
import { HttpUtil } from '@/utils';
import { faultText } from '@/lib/notice';
import SSHInstallDialog, { type Deployment } from '../nodes/SSHInstallDialog';
import { Verification } from '../nodes/SSHHostCheck';
import { SavedSSH } from '../nodes/RemovedNodes';

type Pending = { uid: string; domain: string; port: number };

export default function FirstServer({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const { t } = useTranslation();
  const [pending, setPending] = useState<Pending>();
  const [target, setTarget] = useState<Deployment>();
  const [domain, setDomain] = useState('');
  const [port, setPort] = useState('51820');
  const [admin, setAdmin] = useState('admin');
  const [group, setGroup] = useState('default');
  const [tag, setTag] = useState('qd');
  const [error, setError] = useState('');
  const [forget, setForget] = useState(false);
  const [busy, setBusy] = useState('');
  const [verify, setVerify] = useState(false);
  const host = domain.trim().toLowerCase();
  const valid = [admin, group, tag].every((v) => /^[A-Za-z0-9_-]{1,32}$/.test(v))
    && /^[a-z0-9.-]+\.[a-z]{2,}$/.test(host) && Number.isInteger(+port) && +port >= 1 && +port <= 65535;

  useEffect(() => {
    if (target) return;
    let live = true;
    setPending(undefined);
    void HttpUtil.get<Pending>('/client/api/ssh/pending', undefined, { silent: true }).then((msg) => {
      if (!live) return;
      if (msg.success && msg.obj) setPending(msg.obj);
      else setError(faultText(msg.code || 'A404', t));
    });
    return () => { live = false; };
  }, [target, t]);

  async function resolve(action: 'discard' | 'status') {
    if (!pending || busy) return;
    setBusy(action);
    setError('');
    const msg = await HttpUtil.post('/client/api/ssh/' + action, { uid: pending.uid }, { silent: true, timeout: 35000 });
    setBusy('');
    if (!msg.success) setError(faultText(msg.code || 'A412', t));
    else if (action === 'status') onDone();
    else {
      setForget(false);
      setPending({ uid: '', domain: '', port: 0 });
    }
  }

  if (target) return <SSHInstallDialog target={target} onDone={onDone} onClose={() => {
    setPending(undefined);
    setTarget(undefined);
    setVerify(false);
  }} />;

  return (
    <Dialog open title={t('pages.nodes.ssh.firstTitle')} onOpenChange={(open) => !open && !busy && onClose()}
      autoHeight width={560} hideClose={!!busy} confirmLoading={!!busy}
      footer={<Button disabled={!!busy} onClick={onClose}>{t('close')}</Button>}>
      <div className="ssh-verify__result">
        {error && <span role="alert">{error}</span>}
        {!pending ? !error && t('loading') : pending.uid ? <>
          <strong>{pending.domain}:{pending.port}</strong>
          <span>{t('pages.nodes.ssh.resume')}</span>
          <Button disabled={!!busy} variant="primary" loading={busy === 'status'} onClick={() => void resolve('status')}>
            {t('pages.nodes.ssh.checkQD')}
          </Button>
          {forget && <span role="alert">{t('pages.nodes.ssh.discardWarning')}</span>}
          <Button disabled={!!busy} loading={busy === 'discard'} onClick={() => forget ? void resolve('discard') : setForget(true)}>
            {t(forget ? 'pages.nodes.ssh.confirmDiscard' : 'pages.nodes.ssh.discard')}
          </Button>
        </> : verify ? <>
          <strong>{tag} · {host}:{port}</strong>
          <Button onClick={() => setVerify(false)}>{t('pages.nodes.ssh.editFirst')}</Button>
          <Verification domain={host} first action={t('pages.nodes.ssh.credentials')} onReady={(ssh) => setTarget({
            ref: { id: 1, uid: '', editBase: '' }, tag, domain: host, port: +port, first: { admin, group }, ssh,
          })} />
        </> : <>
          <span>{t('pages.nodes.ssh.firstHelp')}</span>
          <div className="ssh-verify__address">
            <Field label={t('pages.nodes.ssh.domain')}>
              <Input value={domain} onChange={(e) => setDomain(e.target.value)} placeholder="qd.example.com" spellCheck={false} autoCapitalize="none" />
            </Field>
            <Field label={t('pages.nodes.ssh.qdPort')}>
              <Input type="number" min={1} max={65535} value={port} onChange={(e) => setPort(e.target.value)} />
            </Field>
          </div>
          <div className="node-form-grid">
            {([['tag', tag, setTag], ['admin', admin, setAdmin], ['group', group, setGroup]] as const).map(([name, value, set]) => (
              <Field key={name} label={t('pages.nodes.ssh.' + name)}>
                <Input value={value} onChange={(e) => set(e.target.value)} autoCapitalize="none" spellCheck={false} maxLength={32} />
              </Field>
            ))}
          </div>
          <span>{t('pages.nodes.ssh.tagHelp')}</span>
          <Button disabled={!valid} variant="primary" onClick={() => setVerify(true)}>{t('pages.nodes.ssh.title')}</Button>
        </>}
        {!verify && <SavedSSH first />}
      </div>
    </Dialog>
  );
}
