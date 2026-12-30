import type { TFunction } from 'i18next';

export class ClientFault extends Error {}

export type NodeIssue = { name: string; code: string };

export function missingNodes(data: { missing?: string[] | null; issues?: NodeIssue[] | null }, t: TFunction): string[] {
  const { missing, issues } = data;
  return (missing || []).map((name, i) => {
    const issue = issues?.[i];
    return issue?.name && issue.code ? faultText(issue.code, t, name, issue.name) : name;
  });
}

export function faultDetail(code: unknown, t: TFunction, detail: string): string {
  if (typeof code !== 'string' || !/^[CA]\d{3}$/.test(code)) return detail;
  const label = t('faults.label', { code, defaultValue: code });
  return detail && detail !== code ? label + ' · ' + detail : label;
}

export function faultText(code: unknown, t: TFunction, fallback = '', subject?: unknown): string {
  if (typeof code !== 'string' || !/^[CA]\d{3}$/.test(code)) return fallback;
  if (code === 'A100' && fallback) return faultDetail(code, t, fallback);
  const message = t('faults.' + code, { defaultValue: fallback });
  const detail = typeof subject === 'string' && subject ? subject + ' · ' + message : message;
  return faultDetail(code, t, detail);
}

const said: [RegExp, string, (m: RegExpMatchArray) => Record<string, string>][] = [
  [/^Subscription unchanged while a restore awaits confirmation\.$/, 'restoring', () => ({})],
  [/^Nodes disagree about the subscription at the same revision\.$/, 'conflict', () => ({})],
  [/^Only older subscription data is available\.$/, 'outdated', () => ({})],
  [/^Couldn't reach any server to update the subscription\./, 'unreachable', () => ({})],
  [/^Subscription added: (\d+) of (\d+) servers reachable\.$/, 'added', (m) => ({ n: m[1], total: m[2] })],
  [/^Subscription updated: (\d+) of (\d+) servers reachable\.$/, 'updated', (m) => ({ n: m[1], total: m[2] })],
  [/^The list of servers changed\. (\d+) available now\.$/, 'serversChanged', (m) => ({ n: m[1] })],
  [/^Your subscription no longer includes the exit server\.$/, 'exitGone', () => ({})],
  [/^There's no server to connect to on this network\.$/, 'noServer', () => ({})],
  [/^Connected via (.+)\.$/, 'connected', (m) => ({ node: m[1] })],
  [/^Disconnected\.$/, 'disconnected', () => ({})],
  [/^The exit server isn't included in your subscription\.$/, 'exitRefused', () => ({})],
  [/^This subscription is no longer valid\./, 'invalid', () => ({})],
  [/disabled by the administrator/i, 'disabled', () => ({})],
  [/^This subscription has expired\.$/, 'expired', () => ({})],
  [/too old for the network: update qd to (.+?)\.?$/i, 'tooOld', (m) => ({ version: m[1] })],
  [/blocked by the administrator/i, 'blocked', () => ({})],
  [/allowance of devices/i, 'devices', () => ({})],
];

export function noticeText(text: string, t: TFunction): string {
  if (/^[CA]\d{3}$/.test(text)) return faultText(text, t, text);
  if (text.startsWith("Couldn't connect:")) return faultText('C100', t);
  if (/^The update to \S+ failed:/.test(text)) return faultText('C301', t);
  if (text === "The update didn't start, so the previous version is back.") return faultText('C302', t);
  for (const [pattern, key, args] of said) {
    const m = text.match(pattern);
    if (m) return t(`client.notice.${key}`, args(m));
  }
  return text;
}
