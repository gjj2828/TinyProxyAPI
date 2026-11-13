package main

import (
	"net"
	"testing"
)

// TestListenOrError_FailsWhenPortTaken 自己占住一个端口，再监听同一个地址，
// 必须返回错误——这是「端口被占用时明确报错并退出」的基础。
func TestListenOrError_FailsWhenPortTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占用端口失败: %v", err)
	}
	defer taken.Close()

	if _, err := listenOrError(taken.Addr().String()); err == nil {
		t.Fatal("端口已被占用时 listenOrError 应返回错误")
	}
}

// TestListenOrError_SucceedsOnFreePort 空闲端口应成功监听。
func TestListenOrError_SucceedsOnFreePort(t *testing.T) {
	ln, err := listenOrError("127.0.0.1:0")
	if err != nil {
		t.Fatalf("空闲端口应监听成功: %v", err)
	}
	_ = ln.Close()
}
