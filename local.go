package main

import (
	"fmt"
	"net"
	"strings"
)

type InterfaceList struct {
	Name     string `json:"name"`
	Up       bool   `json:"up"`
	IPList   string `json:"ips"`
	Hardware string `json:"mac"`
}

// 获取本机网卡信息
func GetLocalInterfaces() []InterfaceList {
	ifaces, err := net.Interfaces()
	if err != nil {
		fmt.Println("获取网卡失败：", err)
		return []InterfaceList{}
	}
	info := []InterfaceList{}
	for _, ifi := range ifaces {
		// 跳过环回lo
		if ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		if_status := true
		if ifi.Flags&net.FlagRunning == 0 { // 值为0时表示物理状态down
			if_status = false
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			addrs = []net.Addr{}
		}
		var ipArr []string
		for _, addr := range addrs {
			ipArr = append(ipArr, addr.String())
		}
		info = append(info, InterfaceList{ifi.Name, if_status, strings.Join(ipArr, ","), ifi.HardwareAddr.String()})
	}
	return info
}
