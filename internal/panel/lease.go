package panel

import (
	"encoding/json"

	"github.com/jaywehosl/qd/internal/fault"
)

func (f *Fleet) reserve(nodes []NodeHealth, id, mode string) (func(), error) {
	failures := make([]error, len(nodes))
	release := func() {
		parallel(len(nodes), func(i int) {
			f.ask(nodes[i].NodeAddress, "db.release", map[string]string{"id": id})
		})
	}
	parallel(len(nodes), func(i int) {
		n := nodes[i]
		data, err := f.ask(n.NodeAddress, "db.reserve", map[string]any{"id": id, "mode": mode, "base": n.stamp()})
		var ack struct{ ID string }
		if err == nil {
			err = json.Unmarshal(data, &ack)
		}
		if err == nil && ack.ID != id {
			err = fault.Errorf(fault.Receipt, "invalid reservation acknowledgement")
		}
		failures[i] = err
	})
	for i, e := range failures {
		if e != nil {
			release()
			return nil, fault.WithSubject(fault.Errorf(adminCode(e, fault.NoReply), "%s: %w", nodes[i].Tag, e), nodes[i].Tag)
		}
	}
	return release, nil
}
