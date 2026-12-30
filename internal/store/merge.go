package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jaywehosl/qd/internal/netstate"
)

type MergeOption struct {
	Area   string `json:"area"`
	Blocks int    `json:"blocks,omitempty"`
	RowChange
}

type Comparison struct {
	Options       []MergeOption
	local, source *Snapshot
	nodeLabels    map[string]bool
}

type MergeConflict struct {
	Reason string `json:"reason"`
	Item   string `json:"item,omitempty"`
}

func (e *MergeConflict) Error() string {
	return strings.TrimSpace("incompatible selection: " + e.Reason + " " + e.Item)
}

func (s *Snapshot) hasIngress(admin string) bool {
	for _, c := range s.Clients {
		if c.UUID != admin {
			continue
		}
		group := s.Group(c.GroupID)
		if group == nil {
			return false
		}
		for _, e := range s.Entrypoints {
			node := s.Node(e.NodeID)
			if e.Enable && node != nil && node.Enable && node.Role == netstate.RoleIngress && slices.Contains(group.EntrypointIDs, e.ID) {
				return true
			}
		}
	}
	return false
}

func (s *Snapshot) checkSelection(base *Snapshot, admin string) error {
	if s.Admin(admin) == "" || s.Admin(admin) != base.Admin(admin) || base.hasIngress(admin) && !s.hasIngress(admin) {
		return &MergeConflict{Reason: "admin"}
	}
	names := map[string]bool{}
	unique := func(area, name string) bool {
		key := area + "/" + name
		if names[key] {
			return false
		}
		names[key] = true
		return true
	}
	for _, n := range s.Nodes {
		if !unique("nodes", n.Tag) {
			return &MergeConflict{Reason: "tag", Item: shortValue(n.Tag)}
		}
	}
	for _, c := range s.Clients {
		if c.GroupID != 0 && s.Group(c.GroupID) == nil {
			return &MergeConflict{Reason: "group", Item: shortValue(c.Tag)}
		}
		if !unique("clients", c.Tag) {
			return &MergeConflict{Reason: "tag", Item: shortValue(c.Tag)}
		}
		if !unique("uuid", c.UUID) {
			return &MergeConflict{Reason: "key", Item: shortValue(c.Tag)}
		}
	}
	entries := map[int]bool{}
	for _, e := range s.Entrypoints {
		entries[e.ID] = true
		if !unique("entrypoints", fmt.Sprintf("%d/%d", e.NodeID, e.Port)) {
			return &MergeConflict{Reason: "port", Item: strconv.Itoa(e.Port)}
		}
	}
	for _, g := range s.Groups {
		if !unique("groups", g.Tag) {
			return &MergeConflict{Reason: "tag", Item: shortValue(g.Tag)}
		}
		for _, id := range g.EntrypointIDs {
			if !entries[id] {
				return &MergeConflict{Reason: "entry", Item: shortValue(g.Tag)}
			}
		}
	}
	for _, r := range s.Records {
		if !unique("dns", strings.ToLower(r.Suffix)) {
			return &MergeConflict{Reason: "dns", Item: shortValue(r.Suffix)}
		}
	}
	if err := s.Settings.validateEdit(); err != nil {
		return &MergeConflict{Reason: "settings", Item: err.Error()}
	}
	return s.Check(base.Key, admin)
}

func alignIDs[T any](local, incoming []T, identify func(*T) (string, *int)) ([]T, map[int]int) {
	byUID := make(map[string]int, len(local))
	used := make(map[int]bool, len(local))
	for i := range local {
		uid, id := identify(&local[i])
		byUID[uid] = *id
		used[*id] = true
	}
	rows := slices.Clone(incoming)
	mapped := make(map[int]int, len(rows))
	for i := range rows {
		uid, id := identify(&rows[i])
		if existing := byUID[uid]; existing != 0 {
			mapped[*id] = existing
		} else if !used[*id] {
			mapped[*id] = *id
			used[*id] = true
		}
	}
	free := 1
	for i := range rows {
		_, id := identify(&rows[i])
		if mapped[*id] == 0 {
			for used[free] {
				free++
			}
			mapped[*id] = free
			free++
		}
		*id = mapped[*id]
	}
	return rows, mapped
}

func (s *Snapshot) aligned(source *Snapshot) *Snapshot {
	out := *source
	var entries, groups, clients map[int]int
	out.Entrypoints, entries = alignIDs(s.Entrypoints, source.Entrypoints, func(e *netstate.Entrypoint) (string, *int) { return e.UID, &e.ID })
	out.Groups, groups = alignIDs(s.Groups, source.Groups, func(g *netstate.Group) (string, *int) { return g.UID, &g.ID })
	out.Clients, clients = alignIDs(s.Clients, source.Clients, func(c *netstate.Client) (string, *int) { return c.UID, &c.ID })
	out.Records, _ = alignIDs(s.Records, source.Records, func(r *DNSRecord) (string, *int) { return r.UID, &r.ID })
	for i, g := range out.Groups {
		ids := slices.Clone(g.EntrypointIDs)
		for j, id := range ids {
			ids[j] = entries[id]
		}
		slices.Sort(ids)
		out.Groups[i].EntrypointIDs = ids
	}
	for i, c := range out.Clients {
		out.Clients[i].GroupID = groups[c.GroupID]
	}
	out.Blocked = slices.Clone(source.Blocked)
	for i, b := range out.Blocked {
		out.Blocked[i].Client = clients[b.Client]
	}
	return &out
}

func coupled(area, field string) string {
	switch area + "/" + field {
	case "settings/echSecret", "settings/echName":
		return "ech"
	case "settings/clientVersion", "settings/clientReleases":
		return "release"
	case "dns/v4", "dns/v6", "dns/allow":
		return "answer"
	}
	return field
}

func (s *Snapshot) Compare(source *Snapshot) (*Comparison, error) {
	if err := s.SameNodes(source); err != nil {
		return nil, err
	}
	m := &Comparison{local: s, source: s.aligned(source), nodeLabels: map[string]bool{}}
	labels := map[string]int{}
	for _, e := range s.Entrypoints {
		if n := s.Node(e.NodeID); n != nil && e.Remark == n.Tag {
			labels[e.UID] = n.ID
		}
	}
	for _, e := range m.source.Entrypoints {
		if n := m.source.Node(e.NodeID); n != nil && labels[e.UID] == n.ID && e.Remark == n.Tag {
			m.nodeLabels[e.UID] = true
		}
	}
	before, after := s.entities(), m.source.entities()
	blocks := map[string]int{}
	for _, rows := range []map[string]comparedRow{before["devices"], after["devices"]} {
		for id := range rows {
			client, _, _ := strings.Cut(id, "/")
			blocks[client]++
		}
	}
	for _, diff := range differences(before, after, 0) {
		for _, row := range diff.Rows {
			if diff.Area == "devices" {
				uid, _, _ := strings.Cut(row.id, "/")
				if _, ok := before["clients"][uid]; !ok {
					continue
				}
				if _, ok := after["clients"][uid]; !ok {
					continue
				}
			}
			if row.Kind != "changed" {
				item := MergeOption{Area: diff.Area, RowChange: row}
				if diff.Area == "clients" {
					item.Blocks = blocks[row.id]
				}
				m.Options = append(m.Options, item)
				continue
			}
			bundles := map[string]int{}
			for _, change := range row.Fields {
				if diff.Area == "entrypoints" && change.Field == "remark" && m.nodeLabels[row.id] {
					continue
				}
				key := coupled(diff.Area, change.Field)
				i, ok := bundles[key]
				if !ok {
					i = len(m.Options)
					bundles[key] = i
					item := MergeOption{Area: diff.Area, RowChange: row}
					item.Fields = nil
					m.Options = append(m.Options, item)
				}
				m.Options[i].Fields = append(m.Options[i].Fields, change)
			}
		}
	}
	return m, nil
}

func mergeFields(old, incoming comparedRow, fields []FieldChange) (comparedRow, error) {
	var a, b map[string]json.RawMessage
	if err := json.Unmarshal([]byte(old.data), &a); err != nil {
		return old, err
	}
	if err := json.Unmarshal([]byte(incoming.data), &b); err != nil {
		return old, err
	}
	for _, change := range fields {
		value, ok := b[change.Field]
		if !ok {
			return old, errors.New("missing source field")
		}
		a[change.Field] = value
	}
	raw, err := json.Marshal(a)
	old.data = string(raw)
	return old, err
}

func unpack[T any](rows map[string]comparedRow, order func(T, T) int) ([]T, error) {
	out := make([]T, 0, len(rows))
	for _, row := range rows {
		var v T
		if err := json.Unmarshal([]byte(row.data), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	slices.SortFunc(out, order)
	return out, nil
}

func (m *Comparison) Combine(picks []int, admin string) (*Snapshot, error) {
	if len(picks) == 0 {
		return nil, errors.New("select at least one change")
	}
	rows, source := m.local.entities(), m.source.entities()
	last := -1
	for _, i := range picks {
		if i <= last || i >= len(m.Options) {
			return nil, errors.New("invalid selection of changes")
		}
		last = i
		item := m.Options[i]
		area, id := item.Area, item.id
		if rows[area] == nil {
			rows[area] = map[string]comparedRow{}
		}
		switch item.Kind {
		case "added":
			rows[area][id] = source[area][id]
		case "removed":
			delete(rows[area], id)
		case "changed":
			row, err := mergeFields(rows[area][id], source[area][id], item.Fields)
			if err != nil {
				return nil, err
			}
			rows[area][id] = row
		}
	}

	out := &Snapshot{Key: m.local.Key, Revision: m.local.Revision}
	if err := json.Unmarshal([]byte(rows["settings"]["network"].data), &out.Settings); err != nil {
		return nil, err
	}
	var err error
	if out.Nodes, err = unpack(rows["nodes"], func(a, b netstate.Node) int { return cmp.Compare(a.ID, b.ID) }); err != nil {
		return nil, err
	}
	if out.Entrypoints, err = unpack(rows["entrypoints"], func(a, b netstate.Entrypoint) int { return cmp.Compare(a.ID, b.ID) }); err != nil {
		return nil, err
	}
	if out.Groups, err = unpack(rows["groups"], func(a, b netstate.Group) int { return cmp.Compare(a.ID, b.ID) }); err != nil {
		return nil, err
	}
	if out.Clients, err = unpack(rows["clients"], func(a, b netstate.Client) int { return cmp.Compare(a.ID, b.ID) }); err != nil {
		return nil, err
	}
	if out.Records, err = unpack(rows["dns"], func(a, b DNSRecord) int { return strings.Compare(a.Suffix, b.Suffix) }); err != nil {
		return nil, err
	}
	for i, node := range out.Nodes {
		old := m.local.Node(node.ID)
		out.Nodes[i].CertPath, out.Nodes[i].KeyPath = old.CertPath, old.KeyPath
	}
	for i, e := range out.Entrypoints {
		if m.nodeLabels[e.UID] {
			if n := out.Node(e.NodeID); n != nil {
				out.Entrypoints[i].Remark = n.Tag
			}
		}
	}
	created := map[string]int64{}
	known := map[string]bool{}
	for _, c := range m.source.Clients {
		created[c.UID] = c.CreatedAt
	}
	for _, c := range m.local.Clients {
		known[c.UID] = true
		created[c.UID] = c.CreatedAt
	}
	ids := map[string]int{}
	for i, c := range out.Clients {
		ids[c.UID] = c.ID
		out.Clients[i].CreatedAt = created[c.UID]
	}
	for id, block := range source["devices"] {
		uid, _, _ := strings.Cut(id, "/")
		if !known[uid] && ids[uid] != 0 {
			if rows["devices"] == nil {
				rows["devices"] = map[string]comparedRow{}
			}
			rows["devices"][id] = block
		}
	}
	for key := range rows["devices"] {
		uid, fp, _ := strings.Cut(key, "/")
		if id := ids[uid]; id != 0 {
			out.Blocked = append(out.Blocked, Block{Client: id, Fingerprint: fp})
		}
	}
	slices.SortFunc(out.Blocked, func(a, b Block) int {
		if a.Client != b.Client {
			return cmp.Compare(a.Client, b.Client)
		}
		return strings.Compare(a.Fingerprint, b.Fingerprint)
	})
	if err = out.checkSelection(m.local, admin); err != nil {
		return nil, err
	}
	return out, nil
}
