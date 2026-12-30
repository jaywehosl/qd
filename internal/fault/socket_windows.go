package fault

import "golang.org/x/sys/windows"

func init() {
	routes = append(routes, windows.WSAENETDOWN, windows.WSAENETUNREACH, windows.WSAEHOSTUNREACH)
	ports = append(ports, windows.WSAEADDRINUSE)
}
