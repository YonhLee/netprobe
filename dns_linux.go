// dns_linux.go   //go:build !windows

package main

import (
	"bufio"
	"os"
	"strings"
)

func GetWindowsDNS() []string {
	file, err := os.Open("/etc/resolv.conf")
	if err != nil {
		return nil
	}
	defer file.Close()

	var out []string
	// 逐行扫描
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text() // 获取当前行内容
		if strings.HasPrefix(line, "nameserver") {
			segs := strings.Fields(line)
			if len(segs) > 0 {
				out = append(out, segs[len(segs)-1])
			}
		}

	}
	// 检查扫描过程中是否出错
	if err := scanner.Err(); err != nil {
		return nil
	}
	return out
}
