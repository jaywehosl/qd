//go:build windows

package main

import (
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/jaywehosl/qd/internal/qcli/windivert"
)

var (
	procNotifyRouteChange2      = iphlpapi.NewProc("NotifyRouteChange2")
	procNotifyIpInterfaceChange = iphlpapi.NewProc("NotifyIpInterfaceChange")
	procCancelMibChangeNotify2  = iphlpapi.NewProc("CancelMibChangeNotify2")
	routeCallback               = syscall.NewCallback(routeChanged)
	watchers                    sync.Map
	watcherID                   atomic.Uintptr
)

type routeWatcher struct {
	id      uintptr
	changed chan struct{}
	monitor *windivert.Monitor
	handles []syscall.Handle
	close   sync.Once
}

func watchRoutes() (*routeWatcher, error) {
	w := &routeWatcher{id: watcherID.Add(1), changed: make(chan struct{}, 1), monitor: capture.Load()}
	watchers.Store(w.id, w)
	for _, proc := range []*syscall.LazyProc{procNotifyRouteChange2, procNotifyIpInterfaceChange} {
		var handle syscall.Handle
		code, _, _ := proc.Call(afUnspec, routeCallback, w.id, 0, uintptr(unsafe.Pointer(&handle)))
		if code != 0 {
			w.Close()
			return nil, syscall.Errno(code)
		}
		w.handles = append(w.handles, handle)
	}
	return w, nil
}

func routeChanged(id, _, _ uintptr) uintptr {
	if held, ok := watchers.Load(id); ok {
		w := held.(*routeWatcher)
		w.monitor.Changed()
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
	return 0
}

func (w *routeWatcher) Changed() <-chan struct{} { return w.changed }

func (w *routeWatcher) Close() error {
	w.close.Do(func() {
		watchers.Delete(w.id)
		for _, handle := range w.handles {
			procCancelMibChangeNotify2.Call(uintptr(handle))
		}
		w.handles = nil
	})
	return nil
}
