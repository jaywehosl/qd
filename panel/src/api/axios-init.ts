import axios from 'axios';
import i18next from 'i18next';
import type { AxiosError, AxiosResponse, InternalAxiosRequestConfig } from 'axios';

import { clientUnreachable, showSessionGone } from '@/lib/client-closed';
import { restarting } from '@/lib/handover';
import { faultDetail, faultText, missingNodes } from '@/lib/notice';
import { readLocalToken } from './localToken';

export function setupAxios(): void {
  const localToken = readLocalToken();

  axios.interceptors.request.use((config: InternalAxiosRequestConfig) => {
    if (localToken) config.headers.set('X-QD-Token', localToken);
    return config;
  });

  axios.interceptors.response.use(
    async (response: AxiosResponse) => {
      const { config, data } = response;
      if (data?.success === false && data.code && /^\/(panel|client)\//.test(config.url || '')) {
        data.msg = faultText(data.code, i18next.t, data.msg, data.subject);
      }
      if (config.url?.startsWith('/panel/') && data?.success === false && Array.isArray(data.obj?.nodes)) {
        const unknown = data.obj.nodes.filter((n: { unknown?: boolean }) => n.unknown);
        if (unknown.length) {
          data.msg = faultDetail('A309', i18next.t, i18next.t('pages.index.editUnknown', {
            nodes: unknown.map((n: { tag: string }) => n.tag).join(', '),
          }));
        } else if (data.code === 'A100') {
          const issues = data.obj.nodes.filter((n: { ok?: boolean; skipped?: boolean; code?: string }) => !n.ok && !n.skipped && n.code);
          if (issues.length) data.msg = issues.map((n: { code: string; tag: string; error: string }) =>
            faultText(n.code, i18next.t, n.error, n.tag)).join('\n');
        }
      }
      if (config.url?.startsWith('/panel/') && data?.success === false && data.editConflict) {
        const { revision, change } = data.editConflict;
        const actor = change?.actor && change?.device ? ` · ${change.actor} · ${change.device.slice(0, 8)}` : '';
        data.msg = faultDetail(data.code, i18next.t, i18next.t('editConflict') + ` (r${revision}${actor})`);
        window.dispatchEvent(new Event('qd-edit-conflict'));
      }
      if (config.method === 'post' && config.url?.startsWith('/panel/') && data?.success === false &&
          data.partial?.code && Array.isArray(data.partial.missing) && !config.headers.has('X-QD-Partial')) {
        const proceed = await new Promise<boolean>((resolve) => {
          window.dispatchEvent(new CustomEvent('qd-partial-write', { detail: { missing: missingNodes(data.partial, i18next.t), resolve } }));
        });
        if (proceed) {
          config.headers.set('X-QD-Partial', data.partial.code);
          return axios.request(config);
        }
        data.msg = '';
      }
      return response;
    },
    (error: AxiosError) => {
      if (!error.response && error.code !== 'ERR_CANCELED') {
        if (!restarting()) clientUnreachable();
        return Promise.reject(error);
      }
      if (error.response?.status === 401) {
        showSessionGone();
        return new Promise(() => {});
      }
      return Promise.reject(error);
    },
  );
}
