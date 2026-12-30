package localapi

import (
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

type Push struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

type Feed func() []Push

func (s *Server) websocket(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	feed := s.feed
	s.mu.RUnlock()

	token := r.URL.Query().Get("t")
	if !s.holds(token) {
		http.Error(w, "", http.StatusUnauthorized)
		return
	}
	if !s.isAdmin() {
		http.Error(w, "", http.StatusForbidden)
		return
	}

	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return s.allowed(r.Header.Get("Origin")) },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := conn.NextReader(); err != nil {
				return
			}
		}
	}()

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	active := func() bool {
		if s.holds(token) && s.isAdmin() {
			return true
		}
		msg := websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "admin session ended")
		conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(time.Second))
		return false
	}
	for active() {
		if feed != nil {
			batch := feed()
			if !active() {
				return
			}
			for _, push := range batch {
				conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteJSON(push); err != nil {
					return
				}
			}
		}
		select {
		case <-closed:
			return
		case <-ticker.C:
		}
	}
}
