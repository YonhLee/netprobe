# netprobe

基于 Go 的网络探测与告警工具。通过 ICMP / TCP / DNS 主动探测网络状况，
异常时经 SMTP 发送邮件通知。提供 Web 界面；Windows 下可编译为带系统托盘的
WebView2 桌面窗口。在AI协助下完成的小项目，代码中保留很多注释，是在做的过程中对Go语言理解学习的笔记。

## 功能
- ICMP / TCP / DNS 三类探测，目标可配置、可设超时与降级端口
- 连续失败阈值告警、冷却抑制、恢复通知
- SMTP 告警，自适应 PLAIN/LOGIN 认证，支持 SSL / STARTTLS
- Web 面板：探测状态、历史、本机网卡与 DNS 可用性（独立刷新间隔）
- Windows：WebView2 窗口、关闭隐藏到托盘、右键退出
- Windows / Linux 双平台

## 编译
### Linux amd64程序（Windows 下交叉编译）
```
$env:CGO_ENABLED="0"
$env:GOOS="linux"
$env:GOARCH="amd64"
go build -ldflags "-s -w -X main.version=v1.0.0" -o dist/netprobe-linux-amd64 .

```

### Windows 桌面版（GUI 子系统，无 cmd 窗口，单文件含图标）
```
$env:CGO_ENABLED="0"
$env:GOOS="windows"
$env:GOARCH="amd64"
go build -ldflags "-s -w -X main.version=v1.0.0 -H=windowsgui" -o dist/netprobe-windows-amd64.exe .

```

## 运行
首次运行会在 exe 同目录生成 config.json，按实际环境修改后重启程序。
SMTP 密码不写入配置文件，通过环境变量 NTPROBE_SMTP_PASS 提供。

## 依赖
Go 1.27+；Windows 桌面模式需系统已安装 WebView2 Runtime。


## linux下配置及启用netprobe的service
### 创建netprobe.service文件
 vi netprobe.service
[Unit]
Description=Netprobe 探测服务
After=network.target

[Service]
Type=simple
Environment="NETPROBE_SMTP_PASSWORD=xxx"
ExecStart=/home/netprobe/netprobe-linux-amd64 -config /home/netprobe/config.json -listen 0.0.0.0:8080
Restart=on-failure

[Install]
WantedBy=multi-user.target

### 拷贝添加的netprobe.service到指定目录
cp netprobe.service /etc/systemd/system/

### 重载配置
systemctl daemon-reload

### 启动服务，并设置开机自启动 
systemctl start netprobe
systemctl enable netprobe

## 许可证
MIT
