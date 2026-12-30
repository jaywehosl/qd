import { z } from 'zod';

const RestoreResultSchema = z.object({
  ref: z.string().optional(),
  actor: z.string(),
  device: z.string().optional(),
  at: z.number(),
  finished: z.number().optional(),
  state: z.string(),
  reason: z.string().optional(),
  revision: z.number(),
  digest: z.string().optional(),
});

export type RestoreResult = z.infer<typeof RestoreResultSchema>;

export const NodeRecordSchema = z.object({
  id: z.number(),
  tag: z.string().optional(),
  address: z.string().optional(),
  port: z.number().optional(),
  enable: z.boolean().optional(),
  online: z.boolean().optional(),
  status: z.string().optional(),
  latencyMs: z.number().optional(),
  cpuPct: z.number().optional(),
  memPct: z.number().optional(),
  version: z.string().optional(),
  uptimeSecs: z.number().optional(),
  clientCount: z.number().optional(),
  lastEntryGroups: z.array(z.object({ tag: z.string(), clients: z.number() })).optional(),
  onlineCount: z.number().optional(),
  lastHeartbeat: z.number().optional(),
  lastError: z.string().optional(),
  code: z.string().optional(),
  role: z.enum(['ingress', 'egress']).optional(),
  dnsPrimary: z.string().optional(),
  dnsSecondary: z.string().optional(),
  authority: z.string().optional(),
  certPath: z.string().optional(),
  keyPath: z.string().optional(),
  revision: z.number().optional(),
  uid: z.string().optional(),
  editBase: z.string().optional(),
  digest: z.string().optional(),
  busy: z.string().optional(),
  network: z.string().optional(),
  localCopy: z.object({ revision: z.number(), digest: z.string() }).optional(),
  editNotice: z.object({
    ref: z.string(), action: z.string(), at: z.number(), revision: z.number(),
    confirmed: z.number(), missing: z.number(), skipped: z.number(), unknown: z.number(),
    retirement: z.string().optional(),
    retirementSkipped: z.boolean().optional(),
  }).optional(),
  restoreUnread: z.boolean().optional(),
  restoreSplit: z.boolean().optional(),
  restore: RestoreResultSchema.optional(),
  actor: z.string().optional(),
  mismatch: z.boolean().optional(),
  joining: z.boolean().optional(),
  observedUID: z.string().optional(),
  pendingUntil: z.number().optional(),
  membershipPending: z.boolean().optional(),
  exclusions: z.object({
    ref: z.string(),
    nodes: z.array(z.object({ uid: z.string(), tag: z.string(), address: z.string(), revision: z.number() })),
  }).optional(),
  change: z.object({ actor: z.string(), device: z.string(), action: z.string(), at: z.number() }).optional(),
  appliedRevision: z.number().optional(),
  natSlot: z.number().optional(),
}).loose();

export const NodeListSchema = z.array(NodeRecordSchema);

export const ProbeResultSchema = z.object({
  status: z.string(),
  latencyMs: z.number().optional(),
  error: z.string().optional(),
  code: z.string().optional(),
}).loose();

export const NodeEditSchema = z.object({
  id: z.number().optional(),
  tag: z.string().trim().min(1, 'pages.nodes.toasts.fillRequired'),
  role: z.enum(['ingress', 'egress']),
  port: z.number().int().min(1).max(65535),
  dnsPrimary: z.string().trim(),
  dnsSecondary: z.string().trim(),
  authority: z.string().trim(),
  certPath: z.string().trim(),
  keyPath: z.string().trim(),
  address: z.string().trim().min(1, 'pages.nodes.toasts.fillRequired'),
});

export const NodeFormSchema = NodeEditSchema.extend({
  uuid: z.string(),
  networkKey: z.string().trim().min(1, 'pages.nodes.toasts.fillRequired'),
  enable: z.boolean(),
  natSlot: z.number().int().min(0, 'pages.nodes.toasts.noNatSlot'),
});

export type NodeRecord = z.infer<typeof NodeRecordSchema>;
export type ProbeResult = z.infer<typeof ProbeResultSchema>;
export type NodeFormValues = z.infer<typeof NodeFormSchema>;
export type NodeEditValues = z.infer<typeof NodeEditSchema>;
