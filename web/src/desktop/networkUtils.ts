// SPDX-License-Identifier: GPL-3.0-or-later

import type {
  NetworkConfig,
  NetworkInterfaceConfig,
  NetworkOverview,
  StaticRouteConfig,
} from './types'

export function buildEnslavedMap(ifaces: NetworkInterfaceConfig[]): Map<string, string> {
  const map = new Map<string, string>()
  for (const iface of ifaces) {
    if (iface.kind !== 'bridge' && iface.kind !== 'bond') continue
    for (const s of iface.slaves || []) {
      const name = String(s || '').trim()
      if (name) map.set(name, iface.name)
    }
  }
  return map
}

export function normalizeInterfaceConfig(
  raw: Partial<NetworkInterfaceConfig> & { name: string },
  enslavedBy?: Map<string, string>,
): NetworkInterfaceConfig {
  const kind: NetworkInterfaceConfig['kind'] =
    raw.kind === 'bond' ? 'bond' : raw.kind === 'bridge' ? 'bridge' : 'physical'
  const isEnslaved = Boolean(enslavedBy?.get(raw.name)) && !raw.vlan_enabled
  const ipv4Mode: NetworkInterfaceConfig['ipv4_mode'] = isEnslaved
    ? 'none'
    : raw.ipv4_mode === 'manual'
      ? 'manual'
      : raw.ipv4_mode === 'none'
        ? 'none'
        : 'dhcp'

  return {
    name: String(raw.name || '').trim(),
    kind,
    bond_mode: kind === 'bond' ? raw.bond_mode || '802.3ad' : '',
    slaves: kind === 'bond' || kind === 'bridge' ? [...(raw.slaves || [])].sort() : [],
    ipv4_mode: ipv4Mode,
    ipv4_address: ipv4Mode === 'manual' ? String(raw.ipv4_address || '').trim() : '',
    ipv4_netmask: ipv4Mode === 'manual' ? String(raw.ipv4_netmask || '').trim() : '',
    ipv4_gateway: ipv4Mode === 'manual' ? String(raw.ipv4_gateway || '').trim() : '',
    ipv4_dns: ipv4Mode === 'manual' ? String(raw.ipv4_dns || '').trim() : '',
    set_default_gateway: !isEnslaved && Boolean(raw.set_default_gateway),
    manual_mtu: Boolean(raw.manual_mtu),
    mtu: Number(raw.mtu) || 1500,
    vlan_enabled: Boolean(raw.vlan_enabled),
    vlan_id: raw.vlan_enabled ? Number(raw.vlan_id) || 0 : 0,
    vlan_filtering: kind === 'bridge' ? Boolean(raw.vlan_filtering) : false,
    ipv6_mode: raw.ipv6_mode === 'auto' ? 'auto' : raw.ipv6_mode === 'manual' ? 'manual' : 'off',
    ipv6_address: raw.ipv6_mode === 'manual' ? String(raw.ipv6_address || '').trim() : '',
    ipv6_prefix_len: raw.ipv6_mode === 'manual' ? Number(raw.ipv6_prefix_len) || 64 : 0,
    ipv6_gateway: raw.ipv6_mode === 'manual' ? String(raw.ipv6_gateway || '').trim() : '',
    ipv6_dns: raw.ipv6_mode === 'manual' ? String(raw.ipv6_dns || '').trim() : '',
    ipv6_default_gateway: Boolean(raw.ipv6_default_gateway),
    dot1x_enabled: Boolean(raw.dot1x_enabled),
    dot1x_auth: raw.dot1x_enabled ? raw.dot1x_auth || 'auto' : 'auto',
    dot1x_username: raw.dot1x_enabled ? String(raw.dot1x_username || '') : '',
    dot1x_password: raw.dot1x_enabled ? String(raw.dot1x_password || '') : '',
  }
}

export function normalizeStaticRoutes(routes?: StaticRouteConfig[] | null): StaticRouteConfig[] {
  return (routes || []).map((r) => ({
    id: String(r.id || ''),
    destination: String(r.destination || '').trim(),
    netmask: String(r.netmask || '').trim(),
    gateway: String(r.gateway || '').trim(),
    interface: String(r.interface || '').trim(),
    metric: Number(r.metric) || 0,
    enabled: Boolean(r.enabled),
  }))
}

export function buildNormalizedNetworkBaseline(ov: NetworkOverview): NetworkConfig {
  const rawIfaces = [...(ov.config?.interfaces || [])]
  const seen = new Set(rawIfaces.map((i) => i.name))
  for (const live of ov.interfaces || []) {
    if (!seen.has(live.name)) {
      seen.add(live.name)
      rawIfaces.push({
        ...live.config,
        name: live.name,
        kind: live.kind === 'virtual' ? 'physical' : live.kind,
      })
    }
  }
  const enslavedBy = buildEnslavedMap(rawIfaces)
  return {
    hostname: String(ov.config?.hostname || '').trim(),
    default_gateway_interface: String(ov.config?.default_gateway_interface || '').trim(),
    manual_dns: Boolean(ov.config?.manual_dns),
    preferred_dns: String(ov.config?.preferred_dns || '').trim(),
    alternative_dns: String(ov.config?.alternative_dns || '').trim(),
    proxy_enabled: Boolean(ov.config?.proxy_enabled),
    proxy_address: String(ov.config?.proxy_address || '').trim(),
    proxy_port: Number(ov.config?.proxy_port) || 80,
    proxy_bypass_local: Boolean(ov.config?.proxy_bypass_local),
    interfaces: rawIfaces.map((i) => normalizeInterfaceConfig(i, enslavedBy)),
    static_routes: normalizeStaticRoutes(ov.config?.static_routes),
  }
}

export function cloneNormalizedNetworkConfig(cfg: NetworkConfig): NetworkConfig {
  const enslavedBy = buildEnslavedMap(cfg.interfaces || [])
  return {
    hostname: String(cfg.hostname || '').trim(),
    default_gateway_interface: String(cfg.default_gateway_interface || '').trim(),
    manual_dns: Boolean(cfg.manual_dns),
    preferred_dns: String(cfg.preferred_dns || '').trim(),
    alternative_dns: String(cfg.alternative_dns || '').trim(),
    proxy_enabled: Boolean(cfg.proxy_enabled),
    proxy_address: String(cfg.proxy_address || '').trim(),
    proxy_port: Number(cfg.proxy_port) || 80,
    proxy_bypass_local: Boolean(cfg.proxy_bypass_local),
    interfaces: (cfg.interfaces || []).map((i) => normalizeInterfaceConfig(i, enslavedBy)),
    static_routes: normalizeStaticRoutes(cfg.static_routes),
  }
}

export function areNormalizedInterfacesEqual(
  aRaw: NetworkInterfaceConfig,
  bRaw: NetworkInterfaceConfig,
  aEnslaved?: Map<string, string>,
  bEnslaved?: Map<string, string>,
): boolean {
  const a = normalizeInterfaceConfig(aRaw, aEnslaved)
  const b = normalizeInterfaceConfig(bRaw, bEnslaved)
  return JSON.stringify(a) === JSON.stringify(b)
}

export function diffNetworkConfigs(
  baseRaw: NetworkConfig | null | undefined,
  draftRaw: NetworkConfig | null | undefined,
): { dirty: boolean; items: string[] } {
  if (!baseRaw || !draftRaw) return { dirty: false, items: [] }
  const base = cloneNormalizedNetworkConfig(baseRaw)
  const draft = cloneNormalizedNetworkConfig(draftRaw)
  const items: string[] = []

  if (draft.hostname !== base.hostname) items.push(`Hostname -> ${draft.hostname}`)
  if (draft.default_gateway_interface !== base.default_gateway_interface) {
    items.push(`Gateway -> ${draft.default_gateway_interface || 'auto'}`)
  }
  if (
    draft.manual_dns !== base.manual_dns ||
    draft.preferred_dns !== base.preferred_dns ||
    draft.alternative_dns !== base.alternative_dns
  ) {
    items.push('DNS settings')
  }
  if (
    draft.proxy_enabled !== base.proxy_enabled ||
    draft.proxy_address !== base.proxy_address ||
    draft.proxy_port !== base.proxy_port ||
    draft.proxy_bypass_local !== base.proxy_bypass_local
  ) {
    items.push('Proxy settings')
  }

  const baseIfaces = new Map(base.interfaces.map((i) => [i.name, i]))
  const draftIfaces = new Map(draft.interfaces.map((i) => [i.name, i]))
  for (const [name, cfg] of draftIfaces) {
    const prev = baseIfaces.get(name)
    if (!prev) {
      items.push(`Create ${cfg.kind} ${name}`)
    } else if (JSON.stringify(prev) !== JSON.stringify(cfg)) {
      items.push(`Update ${name}`)
    }
  }
  for (const [name, cfg] of baseIfaces) {
    if (!draftIfaces.has(name)) {
      items.push(`Delete ${cfg.kind} ${name}`)
    }
  }
  if (JSON.stringify(base.static_routes) !== JSON.stringify(draft.static_routes)) {
    items.push('Static routes')
  }
  return { dirty: items.length > 0, items }
}
