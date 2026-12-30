import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Dialog } from '@/components/ds';
import { faultText } from '@/lib/notice';
import { HttpUtil } from '@/utils';
import { Verification } from './SSHHostCheck';
import SSHInstallDialog, { type Deployment } from './SSHInstallDialog';

type Removed = { id: number; uid: string; receipt: string; tag: string; domain: string; port: number; unverified?: boolean };

export function SavedSSH({ first = false, onForget }: { first?: boolean; onForget?: () => void }) {
  const { t } = useTranslation();
  const base = first ? '/client/api/ssh/' : '/panel/api/nodes/ssh/';
  const [list, setList] = useState<string[]>([]);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState('');
  useEffect(() => {
    let live = true;
    void HttpUtil.get<string[]>(base + 'saved', undefined, { silent: true }).then((msg) => {
      if (!live) return;
      if (msg.success) setList(msg.obj ?? []);
      else setError(faultText(msg.code || 'A404', t));
    });
    return () => { live = false; };
  }, [base, t]);

  async function forget(address: string) {
    setBusy(address);
    setError('');
    const msg = await HttpUtil.post(base + 'forget', { address }, { silent: true });
    if (msg.success) {
      setList((items) => items.filter((item) => item !== address));
      onForget?.();
    } else setError(faultText(msg.code || 'A404', t));
    setBusy('');
  }

  return <>
    {!!list.length && <strong>{t('pages.nodes.ssh.savedLogins')}</strong>}
    {list.map((address) => (
      <div className="ssh-choice" key={address}>
        <span>{address}</span>
        <Button loading={busy === address} disabled={!!busy} onClick={() => void forget(address)}>
          {t('pages.nodes.ssh.forget')}
        </Button>
      </div>
    ))}
    {error && <span role="alert">{error}</span>}
  </>;
}

export default function RemovedNodes({ focus, onClose }: { focus: string; onClose: () => void }) {
  const { t } = useTranslation();
  const [list, setList] = useState<Removed[]>();
  const [site, setSite] = useState<Removed>();
  const [checking, setChecking] = useState(false);
  const [target, setTarget] = useState<Deployment>();
  const [error, setError] = useState('');
  useEffect(() => {
    let live = true;
    void HttpUtil.get<Removed[]>('/panel/api/nodes/ssh/removed', undefined, { silent: true }).then((msg) => {
      if (!live) return;
      if (!msg.success) setError(faultText(msg.code || 'A421', t));
      else {
        const rows = msg.obj ?? [];
        setList(rows);
        if (focus) {
          const selected = rows.find((item) => item.uid === focus);
          if (!selected) setError(t('faults.A421'));
          else setSite(selected);
        }
      }
    });
    return () => { live = false; };
  }, [focus, t]);

  async function checkRetirement(row: Removed) {
    if (checking) return;
    setChecking(true);
    setError('');
    try {
      const { id, uid, domain, port, receipt } = row;
      const msg = await HttpUtil.post<{ state: string }>('/panel/api/nodes/retirement',
        { id, uid, domain, port, receipt }, { silent: true });
      if (!msg?.success || msg.obj?.state !== 'confirmed') {
        setError(faultText(msg?.code || 'A421', t));
        return;
      }
      const confirmed = { ...row, unverified: false };
      setList((rows) => rows?.map((item) => item.receipt === receipt ? confirmed : item));
      setSite(confirmed);
    } catch {
      setError(faultText('A303', t));
    } finally {
      setChecking(false);
    }
  }

  if (target) return <SSHInstallDialog target={target} onClose={() => {
    setTarget(undefined);
    setSite(undefined);
  }} onDone={() => setList((rows) => rows?.filter((item) => item.receipt !== target.receipt))} />;

  return (
    <Dialog open title={t('pages.nodes.ssh.manage')} width={560} autoHeight onOpenChange={(open) => !open && onClose()}
      footer={<Button disabled={checking} onClick={site ? () => { setError(''); setSite(undefined); } : onClose}>{t(site ? 'pages.nodes.ssh.back' : 'close')}</Button>}>
      <div className="ssh-verify__result">
        {error && <span role="alert">{error}</span>}
        {site ? <>
          <strong>{site.tag} · {site.domain}:{site.port}</strong>
          {site.unverified ? <>
            <span>{t('pages.nodes.ssh.unverifiedHelp')}</span>
            <Button loading={checking} onClick={() => void checkRetirement(site)}>{t('pages.nodes.ssh.verifyRetirement')}</Button>
          </> : <>
            <span>{t('pages.nodes.ssh.verifiedRetirement')}</span>
            <span>{t('pages.nodes.ssh.removeScope')}</span>
            <Verification domain={site.domain} action={t('pages.nodes.ssh.credentials')} onReady={(ssh) => setTarget({
              ...site, ref: { id: site.id, uid: site.uid, editBase: '' }, ssh,
            })} />
          </>}
        </> : <>
          <strong>{t('pages.nodes.ssh.retired')}</strong>
          {!list && !error && t('loading')}
          {list?.length === 0 && !error && t('pages.nodes.ssh.noRetired')}
          {list?.map((row) => <Button key={row.receipt} onClick={() => setSite(row)}>
            {row.tag} · {row.domain}:{row.port}{row.unverified && ' · ' + t('pages.nodes.ssh.unverified')}
          </Button>)}
          <SavedSSH />
        </>}
      </div>
    </Dialog>
  );
}
