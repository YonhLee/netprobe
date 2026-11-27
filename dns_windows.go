//go:build windows

package main

import (
	"golang.org/x/sys/windows" // AF_UNSPEC 在这里
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

func GetWindowsDNS() []string {
	lst, err := winipcfg.GetAdaptersAddresses(windows.AF_UNSPEC, winipcfg.GAAFlagDefault)
	if err != nil {
		return nil
	}
	var out []string
	for _, adapter := range lst {
		// 关键过滤：物理链路Down，直接跳过这张网卡
		if adapter.OperStatus == winipcfg.IfOperStatusDown {
			continue
		}
		// 常见物理以太网：6 = IF_TYPE_ETHERNET_CSMACD，71 = IfTypeIEEE80211 无线网卡
		if adapter.IfType != 6 && adapter.IfType != 71 {
			continue
		}
		addrs, err := adapter.LUID.DNS() // 返回 []netip.Addr, error
		if err != nil {
			continue
		}
		for _, a := range addrs {
			out = append(out, a.String())
		}
	}
	return out
}
