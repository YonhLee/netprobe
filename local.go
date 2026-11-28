package main

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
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
func LocalDnsProbe(ctx context.Context, dns []string) map[string]bool {
	// 上下文检测是否有效，无效直接返回
	if ctx.Err() != nil {
		return nil
	}

	// 去重
	var dnss []string
	for _, s := range dns {
		if !slices.Contains(dnss, s) {
			dnss = append(dnss, s)
		}
	}
	// 创建带缓冲通道，通道内元素类型为ProbeResult
	ch := make(chan ProbeResult, len(dnss))

	// `sync` 里的**等待组结构体**，用来**等待一组 goroutine 全部执行完成**，主协程阻塞等待所有子协程结束
	var wg sync.WaitGroup // 等待组结构体，用于等待一组goroutine全部执行完毕，主协程阻塞等待所有子协程结束

	// 遍历所有探测目标，启动goroutine执行单次探测
	for _, t := range dnss {
		target := Target{
			ID:           "",
			Name:         t,
			Kind:         "dns",
			Host:         t,
			Port:         53,
			Domain:       "www.baidu.com",
			FallbackPort: 53,
			TimeoutMS:    3000,
			Enabled:      true,
		}
		wg.Add(1)             //在启动 goroutine 之前执行，新增1个任务计数器。Add函数中传入数字必须和要启动的 goroutine 数量严格匹配。这里每进for循环一次就会添加一个计数器
		go func(tar Target) { // 循环变量t作为参数传入，避免循环变量捕获bug
			defer wg.Done()
			ch <- ProbeOne(ctx, tar) //往通道 `ch` 发送 ProbeResult 结构体值
		}(target)
	}
	wg.Wait() // 阻塞等待所有探测goroutine执行完成
	close(ch) // 全部写入完成后关闭通道，供后续range读取

	// 遍历通道，将结果取出封装返回
	var probeRes = make(map[string]bool)
	for r := range ch {
		probeRes[r.Name] = r.OK
	}
	return probeRes
}
