// main_listen.go
// 监听端口的建立：把「端口被占用」从一行不起眼的日志变成启动期的硬错误。
package main

import (
	"fmt"
	"net"
)

// listenOrError 在 addr 上建立监听。
//
// 单独抽成函数是为了可单测：先自己占住一个端口再调用它，断言返回错误。
// 端口被占用时必须返回错误——旧实现用 http.ListenAndServe，冲突时只在
// 日志里写一行 server error，托盘图标照常出现，看起来在跑其实没监听。
func listenOrError(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败: %w", addr, err)
	}
	return ln, nil
}
