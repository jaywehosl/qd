import { createContext, useContext, useMemo, useState, type ReactNode } from 'react';

interface MetricsPanelValue {
  open: boolean;
  setOpen: (v: boolean) => void;
  toggle: () => void;
  notifyOpen: boolean;
  setNotifyOpen: (v: boolean) => void;
  toggleNotify: () => void;
  backupOpen: boolean;
  operationRef?: string;
  setBackupOpen: (v: boolean, ref?: string) => void;
}

const MetricsPanelContext = createContext<MetricsPanelValue | null>(null);

export function MetricsPanelProvider({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const [notifyOpen, setNotifyOpen] = useState(false);
  const [backupOpen, setBackup] = useState(false);
  const [operationRef, setOperationRef] = useState<string>();
  const value = useMemo<MetricsPanelValue>(
    () => ({
      open,
      setOpen,
      toggle: () => {
        setOpen(!open);
        if (!open) setNotifyOpen(false);
      },
      notifyOpen,
      setNotifyOpen,
      backupOpen,
      operationRef,
      setBackupOpen: (v: boolean, ref?: string) => {
        setOperationRef(ref);
        setBackup(v);
      },
      toggleNotify: () => {
        setNotifyOpen(!notifyOpen);
        if (!notifyOpen) setOpen(false);
      },
    }),
    [open, notifyOpen, backupOpen, operationRef],
  );
  return <MetricsPanelContext.Provider value={value}>{children}</MetricsPanelContext.Provider>;
}

export function useMetricsPanel(): MetricsPanelValue {
  const ctx = useContext(MetricsPanelContext);
  if (!ctx) throw new Error('useMetricsPanel must be used within a MetricsPanelProvider');
  return ctx;
}
