//go:build windows

package main

import (
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// initSystemProxy reads the Windows user Internet Settings registry key once at
// startup. If HTTP_PROXY/HTTPS_PROXY are not already set and the Windows system
// proxy is enabled, it exports them into the current process environment so Go's
// default http.ProxyFromEnvironment seamlessly uses the active system proxy.
func initSystemProxy() {
	if os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "" ||
		os.Getenv("HTTP_PROXY") != "" || os.Getenv("http_proxy") != "" {
		return
	}

	subkey, err := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Internet Settings`)
	if err != nil {
		return
	}
	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subkey, 0, syscall.KEY_READ, &key); err != nil {
		return
	}
	defer syscall.RegCloseKey(key)

	enableName, _ := syscall.UTF16PtrFromString("ProxyEnable")
	var valType uint32
	var enable uint32
	bufLen := uint32(unsafe.Sizeof(enable))
	if err := syscall.RegQueryValueEx(key, enableName, nil, &valType, (*byte)(unsafe.Pointer(&enable)), &bufLen); err != nil || enable == 0 {
		return
	}

	serverName, _ := syscall.UTF16PtrFromString("ProxyServer")
	var size uint32
	if err := syscall.RegQueryValueEx(key, serverName, nil, &valType, nil, &size); err != nil || size == 0 {
		return
	}
	buf := make([]uint16, size/2+1)
	if err := syscall.RegQueryValueEx(key, serverName, nil, &valType, (*byte)(unsafe.Pointer(&buf[0])), &size); err != nil {
		return
	}
	raw := strings.TrimSpace(syscall.UTF16ToString(buf))
	if raw == "" {
		return
	}

	proxyURL := parseWindowsProxyServer(raw)
	if proxyURL == "" {
		return
	}
	_ = os.Setenv("HTTP_PROXY", proxyURL)
	_ = os.Setenv("HTTPS_PROXY", proxyURL)
}

func parseWindowsProxyServer(raw string) string {
	// ProxyServer may be "127.0.0.1:10808" or "http=127.0.0.1:8080;https=127.0.0.1:8080".
	if strings.Contains(raw, "=") {
		var fallback string
		for _, part := range strings.Split(raw, ";") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) != 2 {
				continue
			}
			scheme := strings.ToLower(strings.TrimSpace(kv[0]))
			addr := strings.TrimSpace(kv[1])
			if addr == "" {
				continue
			}
			if !strings.Contains(addr, "://") {
				addr = "http://" + addr
			}
			if scheme == "https" {
				return addr
			}
			if fallback == "" {
				fallback = addr
			}
		}
		return fallback
	}
	if !strings.Contains(raw, "://") {
		return "http://" + raw
	}
	return raw
}
