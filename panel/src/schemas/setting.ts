import { z } from 'zod';

const nonNegativeInt = z.number().int().min(0);

export const AllSettingSchema = z.object({
  networkAvailable: z.boolean().optional(),
  pageSize: z.number().int().min(0).max(1000).optional(),
  refreshMinutes: z.number().optional(),
  blockTier: z.string().optional(),
  blockTif: z.boolean().optional(),
  expireDiff: nonNegativeInt.optional(),
  dnsPrimary: z.string().optional(),
  dnsSecondary: z.string().optional(),
  dnsCache: nonNegativeInt.optional(),
  dnsMinTtl: nonNegativeInt.optional(),
  dnsMaxTtl: nonNegativeInt.optional(),
  dnsStale: nonNegativeInt.optional(),
  mtu: nonNegativeInt.optional(),
  statsSeconds: nonNegativeInt.optional(),
  pool: z.string().optional(),
  brutalMbit: nonNegativeInt.optional(),
  bbrProfile: z.string().optional(),
  ipv6: z.boolean().optional(),
  maxStreams: nonNegativeInt.optional(),
  streamWindowKb: nonNegativeInt.optional(),
  maxStreamWindowKb: nonNegativeInt.optional(),
  connWindowKb: nonNegativeInt.optional(),
  maxConnWindowKb: nonNegativeInt.optional(),
  idleSeconds: nonNegativeInt.optional(),
  keepAliveSeconds: nonNegativeInt.optional(),
  socketBufferKb: nonNegativeInt.optional(),
  echName: z.string().optional(),
  clientVersion: z.string().optional(),
}).loose();

export type AllSettingInput = z.infer<typeof AllSettingSchema>;

export const SettingDraftSchema = AllSettingSchema.extend({
  refreshMinutes: z.number().int().min(1).max(1440),
  dnsPrimary: z.string(),
  dnsSecondary: z.string(),
  dnsCache: z.number().int().min(1).max(1000000),
  dnsMinTtl: nonNegativeInt,
  dnsMaxTtl: z.number().int().min(1),
  mtu: z.number().int().min(576).max(9000),
  pool: z.string().trim().min(1, 'emptyPool'),
  maxStreams: z.number().int().min(16),
  streamWindowKb: z.number().int().min(64),
  maxStreamWindowKb: z.number().int().min(64),
  connWindowKb: z.number().int().min(64),
  maxConnWindowKb: z.number().int().min(64),
  idleSeconds: z.number().int().min(5),
  keepAliveSeconds: z.number().int().min(1),
  socketBufferKb: z.number().int().min(256),
})
  .refine((s) => s.dnsPrimary.trim() || s.dnsSecondary.trim(), 'emptyDns')
  .refine((s) => s.dnsMinTtl <= s.dnsMaxTtl, 'ttlOrder')
  .refine((s) => s.streamWindowKb <= s.maxStreamWindowKb, 'streamOrder')
  .refine((s) => s.connWindowKb <= s.maxConnWindowKb, 'connectionOrder')
  .refine((s) => s.keepAliveSeconds < s.idleSeconds, 'idleOrder');
