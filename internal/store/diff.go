package store

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type FieldChange struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
}

type RowChange struct {
	id     string
	Name   string        `json:"name"`
	Kind   string        `json:"kind"`
	Fields []FieldChange `json:"fields,omitempty"`
}

type Difference struct {
	Area    string      `json:"area"`
	Added   int         `json:"added"`
	Changed int         `json:"changed"`
	Removed int         `json:"removed"`
	Rows    []RowChange `json:"rows,omitempty"`
}

type comparedRow struct {
	name        string
	data        string
	link        string
	description string
}

func (s *Snapshot) entities() map[string]map[string]comparedRow {
	out := map[string]map[string]comparedRow{}
	put := func(area, id, name string, v any, link, label string) {
		if out[area] == nil {
			out[area] = map[string]comparedRow{}
		}
		raw, _ := json.Marshal(v)
		out[area][id] = comparedRow{name: shortValue(name), data: string(raw), link: link, description: label}
	}
	put("settings", "network", "", s.Settings, "", "")
	nodes := map[int]string{}
	for _, n := range s.Nodes {
		nodes[n.ID] = n.Tag
		put("nodes", n.UID, n.Tag, n.Shared(), "", "")
	}
	entries, entryNames := map[int]string{}, map[int]string{}
	for _, e := range s.Entrypoints {
		name := nodes[e.NodeID] + ":" + strconv.Itoa(e.Port)
		entries[e.ID], entryNames[e.ID] = e.UID, name+" · "+e.UID[:min(8, len(e.UID))]
		put("entrypoints", e.UID, name, e, "", "")
	}
	groups, groupNames := map[int]string{}, map[int]string{0: "0"}
	for _, g := range s.Groups {
		groups[g.ID], groupNames[g.ID] = g.UID, shortValue(g.Tag)+" · "+g.UID[:min(8, len(g.UID))]
		var keys, names []string
		for _, id := range g.EntrypointIDs {
			keys = append(keys, entries[id])
			names = append(names, entryNames[id])
		}
		put("groups", g.UID, g.Tag, g, strings.Join(keys, ","), shortValue(strings.Join(names, ", ")))
	}
	ids, tags := map[int]string{}, map[int]string{}
	for _, c := range s.Clients {
		c.CreatedAt = 0
		ids[c.ID], tags[c.ID] = c.UID, c.Tag
		put("clients", c.UID, c.Tag, c, groups[c.GroupID], groupNames[c.GroupID])
	}
	for _, r := range s.Records {
		put("dns", r.UID, r.Suffix, r, "", "")
	}
	for _, b := range s.Blocked {
		id := ids[b.Client] + "/" + b.Fingerprint
		put("devices", id, tags[b.Client]+" · "+OperationRef(id)[:8], true, "", "")
	}
	return out
}

func shortValue(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	n := 0
	for i := range s {
		if n == 96 {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

func displayField(key string, raw json.RawMessage) string {
	switch key {
	case "id", "nodeId", "port", "enable", "admin", "allowExit", "allowDev", "allowCore", "deviceLimit", "groupId", "entrypointIds", "expiryAt", "allow", "ipv6", "mtu", "dnsCache", "dnsMinTtl", "dnsMaxTtl", "dnsStale", "natSlot", "refreshMinutes", "statsSeconds", "brutalMbit", "maxStreams", "streamWindowKb", "maxStreamWindowKb", "connWindowKb", "maxConnWindowKb", "idleSeconds", "keepAliveSeconds", "socketBufferKb", "blockTif":
		return shortValue(string(raw))
	case "tag", "remark", "address", "role", "dnsPrimary", "dnsSecondary", "authority", "suffix", "v4", "v6", "echName", "clientVersion", "bbrProfile", "blockTier":
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return shortValue(value)
		}
	}
	return ""
}

func changedFields(prev, next string) []FieldChange {
	var a, b map[string]json.RawMessage
	if json.Unmarshal([]byte(prev), &a) != nil || json.Unmarshal([]byte(next), &b) != nil {
		return nil
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			a[k] = nil
		}
	}
	var fields []FieldChange
	for k, old := range a {
		if string(old) != string(b[k]) {
			fields = append(fields, FieldChange{Field: k, From: displayField(k, old), To: displayField(k, b[k])})
		}
	}
	slices.SortFunc(fields, func(a, b FieldChange) int { return strings.Compare(a.Field, b.Field) })
	return fields
}

func linkedFields(area string, prev, next comparedRow) []FieldChange {
	fields := changedFields(prev.data, next.data)
	if prev.link == next.link {
		return fields
	}
	key := "groupId"
	if area == "groups" {
		key = "entrypointIds"
	}
	relation := FieldChange{Field: key, From: prev.description, To: next.description}
	for i, field := range fields {
		if field.Field == key {
			fields[i] = relation
			return fields
		}
	}
	return append(fields, relation)
}

func rowFields(area string, row comparedRow) []FieldChange {
	var names []string
	switch area {
	case "clients":
		names = []string{"admin", "enable", "groupId", "expiryAt", "deviceLimit", "allowExit"}
	case "groups":
		names = []string{"entrypointIds", "deviceLimit", "allowExit", "allowDev", "allowCore"}
	case "dns":
		names = []string{"enable", "allow", "v4", "v6"}
	case "entrypoints":
		names = []string{"enable"}
	case "nodes":
		names = []string{"address", "port", "role", "enable"}
	default:
		return nil
	}
	var data map[string]json.RawMessage
	if json.Unmarshal([]byte(row.data), &data) != nil {
		return nil
	}
	var fields []FieldChange
	for _, name := range names {
		value := displayField(name, data[name])
		if name == "groupId" || name == "entrypointIds" {
			value = row.description
		}
		if value != "" || name == "entrypointIds" {
			fields = append(fields, FieldChange{Field: name, To: value})
		}
	}
	return fields
}

func (s *Snapshot) Differences(next *Snapshot) []Difference {
	return differences(s.entities(), next.entities(), 50)
}

func differences(before, after map[string]map[string]comparedRow, limit int) []Difference {
	areas := []string{}
	for area := range before {
		areas = append(areas, area)
	}
	for area := range after {
		if before[area] == nil {
			areas = append(areas, area)
		}
	}
	slices.Sort(areas)
	var out []Difference
	for _, area := range areas {
		diff := Difference{Area: area}
		var ids []string
		for id, prev := range before[area] {
			if v, ok := after[area][id]; !ok {
				diff.Removed++
			} else if v.data != prev.data || v.link != prev.link {
				diff.Changed++
			} else {
				continue
			}
			ids = append(ids, id)
		}
		for id := range after[area] {
			if _, ok := before[area][id]; !ok {
				diff.Added++
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		var names map[string]int
		if area == "groups" || area == "clients" {
			names = make(map[string]int, len(ids))
			for _, id := range ids {
				v, ok := before[area][id]
				if !ok {
					v = after[area][id]
				}
				names[strings.ToLower(v.name)]++
			}
		}
		slices.Sort(ids)
		if limit > 0 && len(ids) > limit {
			ids = ids[:limit]
		}
		for _, id := range ids {
			old, ok := before[area][id]
			now, exists := after[area][id]
			var row RowChange
			switch {
			case !ok:
				row = RowChange{Name: now.name, Kind: "added", Fields: rowFields(area, now)}
			case !exists:
				row = RowChange{Name: old.name, Kind: "removed", Fields: rowFields(area, old)}
			default:
				row = RowChange{Name: old.name, Kind: "changed", Fields: linkedFields(area, old, now)}
			}
			if names != nil && names[strings.ToLower(row.Name)] > 1 {
				row.Name += " · " + id[:min(8, len(id))]
			}
			row.id = id
			diff.Rows = append(diff.Rows, row)
		}
		out = append(out, diff)
	}
	return out
}
