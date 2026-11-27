package main

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"time"
)

//go:embed web/index.html web/app.js web/style.css
var webAssets embed.FS // 嵌入静态资源文件系统，编译时将前端静态资源打包进二进制程序

// 构造HTTP路由处理器，注册页面与API接口路由；入参为Store、Engine、Mailer结构体实例指针，返回http.Handler
func NewHandler(store *Store, engine *Engine, mailer *Mailer) http.Handler {
	mux := http.NewServeMux() // 创建路由多路复用器
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// 只精确匹配根路径 /，子路径直接返回404
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		// 返回内嵌的首页html资源
		serveAsset("web/index.html", "text/html; charset=utf-8")(w, r)
	})
	// 静态资源路由：js脚本
	mux.HandleFunc("/app.js", serveAsset("web/app.js", "application/javascript; charset=utf-8"))
	// 静态资源路由：css样式
	mux.HandleFunc("/style.css", serveAsset("web/style.css", "text/css; charset=utf-8"))
	// 状态查询接口
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		// 校验请求方法，只允许GET。如果post请求/api/status会报405
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "仅支持 GET")
			return
		}
		writeJSON(w, engine.Status()) // 将引擎状态序列化为JSON返回给前端
	})

	mux.HandleFunc("/api/localinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "仅支持 GET")
			return
		}
		// 用 r.Context()：客户端断开或下一次刷新发起时，旧请求被取消，在途探测一并退出
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		writeJSON(w, map[string]any{
			"checked_at":  time.Now().Format(time.RFC3339),
			"interfaces":  GetLocalInterfaces(),
			"dns_servers": LocalDnsProbe(ctx, GetWindowsDNS()),
		})
	})

	// 配置读写接口
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		// GET：读取当前生效配置，同时返回SMTP密码是否由环境变量注入
		case http.MethodGet:
			writeJSON(w, map[string]any{
				"config":            store.Get(),
				"smtp_password_set": SMTPPasswordSet(),
			})
		// POST：提交新配置并保存
		case http.MethodPost:
			var cfg Config
			// 限制请求体最大1MB（**限制最多只能读取 1MB 的数据**），防止超大包攻击
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)) //`r.Body`是前端传过来的 JSON 数据，它是一个**数据流（io.Reader）**
			// 把读到的 JSON 二进制数据，**反序列化，填充到 cfg 这个 Config 结构体变量里**。JSON格式错误、字段类型不匹配、数据超过1MB上限都会报错，失败返回400
			if err := dec.Decode(&cfg); err != nil {
				writeError(w, http.StatusBadRequest, "配置解析失败: "+err.Error())
				return
			}
			// 填充缺失字段默认值
			applyDefaults(&cfg)
			// 进行配置更新，如果操作失败返回400
			if err := store.Update(cfg); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}

			engine.Reload()                                              // 发送重载信号，通知探测调度循环读取新配置
			engine.record(Event{Level: "info", Message: "配置已更新，调度器已重载"}) // 写入信息事件日志
			writeJSON(w, map[string]any{"ok": true})                     // 返回成功JSON响应
		default:
			writeError(w, http.StatusMethodNotAllowed, "仅支持 GET / POST") // 不支持的请求方法，返回405
		}
	})

	// 测试邮件接口
	mux.HandleFunc("/api/mail/test", func(w http.ResponseWriter, r *http.Request) {
		// 不支持的请求方法，返回405
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "仅支持 POST")
			return
		}
		// 调用mailer发送测试邮件
		if err := mailer.SendTest(); err != nil {
			// 发送失败，记录告警事件，返回500错误
			engine.record(Event{Level: "warn", Message: "测试邮件发送失败: " + err.Error()})
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		// 发送成功，记录信息事件，返回成功标识
		engine.record(Event{Level: "info", Message: "测试邮件发送成功"})
		writeJSON(w, map[string]any{"ok": true})
	})
	return mux // 把注册好全部路由的 mux 多路复用器返回，作为整体 Handler 给 http.Server 使用
}

// 读取内嵌静态资源，返回静态文件处理函数
func serveAsset(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 从embed打包的webAssets读取静态文件
		data, err := webAssets.ReadFile(path)
		// 找不到资源，返回500
		if err != nil {
			http.Error(w, "静态资源缺失", http.StatusInternalServerError)
			return
		}
		// 设置响应类型
		w.Header().Set("Content-Type", contentType)
		// 禁止浏览器缓存，每次请求都拉取最新资源
		w.Header().Set("Cache-Control", "no-store")
		// 把文件二进制数据写给前端
		w.Write(data)
	}
}

// 通用工具函数，将入参序列化为JSON并返回给前端
func writeJSON(w http.ResponseWriter, v any) {
	// 设置响应头：JSON格式、utf-8编码，防止中文乱码
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// 禁止浏览器缓存接口返回数据，保证每次拿到最新状态
	w.Header().Set("Cache-Control", "no-store")
	// 直接把JSON编码结果写入响应流
	json.NewEncoder(w).Encode(v)
}

// 输出JSON格式错误响应
func writeError(w http.ResponseWriter, code int, msg string) {
	// 设置响应头：返回JSON，编码utf-8，避免中文乱码
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// 设置HTTP状态码（400/405/500等）
	w.WriteHeader(code)
	// 构造 {"error":"xxx"} 结构，序列化为JSON写给前端
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
