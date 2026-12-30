import type { NodeFormValues } from '@/schemas/node';

type AdminIdentity = { adminUuid: string; adminTag: string; version: string };

function quote(value: string) {
  return "'" + value.replaceAll("'", "'\\''") + "'";
}

export function installCommand(v: NodeFormValues, identity: AdminIdentity) {
  const release = /^v[0-9][0-9A-Za-z.+_-]*$/.test(identity.version) ? identity.version : '';
  const source = `https://raw.githubusercontent.com/jaywehosl/qd/${release || 'main'}/install-node.sh`;
  const secrets = [
    `QD_NETWORK_KEY=${quote(v.networkKey)}`,
    `QD_NODE_UUID=${quote(v.uuid)}`,
    `QD_ADMIN_UUID=${quote(identity.adminUuid)}`,
  ];
  const args = [
    '--tag', v.tag.trim(), '--role', v.role, '--domain', v.address.trim().replace(/:\d+$/, ''),
    '--port', String(v.port), '--node-id', String(v.id), '--nat-slot', String(v.natSlot),
    '--admin', identity.adminTag, ...(release ? ['--version', release] : []),
  ];
  return ` ${secrets.join(' ')} bash <(curl -fsSL ${quote(source)}) ${args.map(quote).join(' ')}`;
}
