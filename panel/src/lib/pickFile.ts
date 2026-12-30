import { readLocalToken } from '@/api/localToken';

const nativeFiles = () => (window as Window & { qdNativeFiles?: boolean }).qdNativeFiles;

export async function saveBackup(blob: Blob, digest: string): Promise<string | null> {
  if (!nativeFiles()) return null;
  const res = await fetch('/client/api/backup/save', {
    method: 'POST',
    headers: { 'X-QD-Token': readLocalToken() || '', 'X-QD-SHA256': digest },
    body: blob,
  });
  const name = await res.text();
  if (!res.ok || !name.endsWith('.db')) throw new Error(name || 'Backup failed');
  return name;
}

export async function pickFile(kind: 'db' | 'qdr', input: HTMLInputElement | null): Promise<File | null> {
  if (!nativeFiles()) {
    input?.click();
    return null;
  }
  const res = await fetch('/client/api/pick/' + kind, {
    method: 'POST',
    headers: { 'X-QD-Token': readLocalToken() || '' },
  });
  if (res.status === 204) return null;
  if (!res.ok) throw new Error(await res.text());
  const name = decodeURIComponent(res.headers.get('X-QD-Filename') || 'qd.' + kind);
  return new File([await res.blob()], name);
}
