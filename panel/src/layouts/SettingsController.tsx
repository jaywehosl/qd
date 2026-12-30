import { useCallback, useEffect, useMemo, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';

import { useAllSettings } from '@/api/queries/useAllSettings';
import { SettingDraftSchema } from '@/schemas/setting';
import { SettingsControllerContext } from '@/layouts/settings-controller-context';

export function SettingsControllerProvider({ children }: { children: ReactNode }) {
  const { t } = useTranslation();
  const settings = useAllSettings();
  const { allSetting, saveAll, spinning, conflicts, paused, saveDisabled, fetched } = settings;

  const invalid = useMemo(() => {
    if (saveDisabled) return '';
    const issue = SettingDraftSchema.safeParse(allSetting).error?.issues[0];
    if (!issue) return '';
    if (issue.code === 'custom' || issue.message === 'emptyPool') {
      return t('pages.settings.' + issue.message);
    }
    const key = issue.path.join('.');
    const field = t('pages.index.fields.' + key, { defaultValue: t('pages.settings.' + key, { defaultValue: key }) });
    if (issue.code === 'too_small') return t('pages.settings.minimum', { field, value: issue.minimum });
    if (issue.code === 'too_big') return t('pages.settings.maximum', { field, value: issue.maximum });
    return t('pages.settings.invalidValue', { field });
  }, [saveDisabled, allSetting, t]);

  const requestSave = useCallback(() => {
    if (!invalid) void saveAll();
  }, [invalid, saveAll]);

  useEffect(() => {
    if (!fetched || saveDisabled || invalid || spinning || paused || conflicts.length) return;
    const id = window.setTimeout(requestSave, 600);
    return () => window.clearTimeout(id);
  }, [fetched, saveDisabled, invalid, spinning, paused, conflicts.length, requestSave]);

  return (
    <SettingsControllerContext.Provider value={{ ...settings, dirty: !saveDisabled, invalid, requestSave }}>
      {children}
    </SettingsControllerContext.Provider>
  );
}
