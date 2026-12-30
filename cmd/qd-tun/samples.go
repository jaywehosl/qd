//go:build windows || linux

package main

import (
	"fmt"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

func reportSpeed(windowOut, windowIn uint64, span time.Duration) {
	say := span.Seconds()
	_, lost := quic.DatagramStats()
	overrun, backlog := quic.ReceiveBacklog()
	gone, sent := quic.LossStats()
	fmt.Printf("speed    %.1f Mbit down, %.1f Mbit up over the last %.0fs; datagrams shed %d, missed %d, unread %d; packets overrun %d, backlog %d, lost %d of %d\n",
		float64(windowIn)*8/say/1e6, float64(windowOut)*8/say/1e6, say, quic.DatagramsShed(), lost, http3.StreamDatagramsDropped(), overrun, backlog, gone, sent)
}
