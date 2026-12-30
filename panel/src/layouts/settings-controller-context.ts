import { createContext, useContext } from 'react';
import type { useAllSettings } from '@/api/queries/useAllSettings';

export type SettingsControllerValue = ReturnType<typeof useAllSettings> & {
  dirty: boolean;
  invalid: string;
  requestSave: () => void;
};

export const SettingsControllerContext = createContext<SettingsControllerValue | null>(null);

export function useSettingsController(): SettingsControllerValue {
  const ctx = useContext(SettingsControllerContext);
  if (!ctx) throw new Error('useSettingsController must be used within a SettingsControllerProvider');
  return ctx;
}
