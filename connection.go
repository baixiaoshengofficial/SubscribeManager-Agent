package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"subscribemanager-agent/internal/mihomo"
)

const protocol = "sm-home-test-v1"

var validTicket = regexp.MustCompile(`^[a-f0-9-]{36}\.[A-Za-z0-9_-]{43}$`)

type target struct {
	NodeID int64          `json:"nodeId"`
	Status string         `json:"status"`
	Proxy  map[string]any `json:"proxy"`
}

type job struct {
	Type          string   `json:"type"`
	ID            string   `json:"id"`
	Method        string   `json:"method"`
	DownloadBytes int64    `json:"downloadBytes"`
	Targets       []target `json:"targets"`
}

type result struct {
	NodeID int64 `json:"nodeId"`
	mihomo.Reading
}

type reply struct {
	Type    string   `json:"type"`
	ID      string   `json:"id"`
	Results []result `json:"results,omitempty"`
}

type measureFunc func(context.Context, []map[string]any) ([]mihomo.Reading, error)

func endpointFor(address, ticket string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return "", errors.New("请填写 SubscribeManager 网页地址")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else if u.Scheme == "http" && (u.Hostname() == "localhost" || ip.IsLoopback()) {
		u.Scheme = "ws"
	} else {
		return "", errors.New("请使用 SubscribeManager 的 HTTPS 地址")
	}
	if !validTicket.MatchString(ticket) {
		return "", errors.New("请使用网页生成的配对令牌")
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = "/api/latency-device/socket", "", "", ""
	return u.String(), nil
}

func connectForever(ctx context.Context, endpoint, ticket string, runner mihomo.Runner, private map[netip.Addr]bool) error {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	coreVersion := mihomo.RuntimeVersion(ctx, runner.Binary)
	log.Printf("测速内核 Mihomo %s", coreVersion)
	wait := time.Second
	for ctx.Err() == nil {
		dial, cancel := context.WithTimeout(ctx, 12*time.Second)
		conn, res, err := websocket.Dial(dial, endpoint, &websocket.DialOptions{
			HTTPClient: client, Subprotocols: []string{protocol, "key." + ticket},
			HTTPHeader: http.Header{
				"X-Subscribe-Manager-Agent-Version": {agentVersion},
				"X-Subscribe-Manager-Agent-Tests":   {methodTCP + "," + methodICMP + "," + methodDownload + "," + methodMulti + ",chunked-download"},
				"X-Subscribe-Manager-Agent-Core":    {coreVersion},
			},
		})
		cancel()
		if err == nil {
			if conn.Subprotocol() != protocol {
				conn.CloseNow()
				return errors.New("服务端不支持此 Agent 协议")
			}
			log.Print("测速 Agent 已上线，等待网页下发任务")
			wait = time.Second
			err = handleConnection(ctx, conn, runner, private)
			conn.CloseNow()
			if ctx.Err() != nil {
				return nil
			}
			switch websocket.CloseStatus(err) {
			case 4001, 4002:
				return errors.New("测速端已移除或在另一个设备上连接")
			}
		} else if res != nil && res.StatusCode == http.StatusUnauthorized {
			return errors.New("配对令牌无效，请在网页添加新的测速端")
		}
		if ctx.Err() != nil {
			return nil
		}
		log.Print("测速端连接断开，正在重连")
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		wait = min(wait*2, 30*time.Second)
	}
	return nil
}

func handleConnection(parent context.Context, conn *websocket.Conn, runner mihomo.Runner, private map[netip.Addr]bool) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	conn.SetReadLimit(384 << 10)
	// Reading stays active during a test so websocket pings are answered and a
	// closed connection stops the local Mihomo process for that job.
	queue := make(chan job, 1)
	disconnected := make(chan error, 1)
	go func() {
		defer cancel()
		for {
			var next job
			if err := wsjson.Read(ctx, conn, &next); err != nil {
				disconnected <- err
				return
			}
			if next.Type != "run" || next.ID == "" {
				continue
			}
			select {
			case queue <- next:
			default:
				disconnected <- errors.New("测速端收到重叠任务")
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return <-disconnected
		case next := <-queue:
			deadline := 25 * time.Second
			if next.Method == methodDownload || next.Method == methodMulti {
				deadline = 55 * time.Second
			}
			probeCtx, stop := context.WithTimeout(ctx, deadline)
			results, err := runJob(probeCtx, next, runner, private)
			stop()
			if ctx.Err() != nil {
				return <-disconnected
			}
			answer := reply{Type: "result", ID: next.ID, Results: results}
			if err != nil {
				answer = reply{Type: "failed", ID: next.ID}
				log.Print("测速失败: ", err)
			} else {
				log.Printf("已测试 %d 个代理节点", len(results))
			}
			write, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = wsjson.Write(write, conn, answer)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return <-disconnected
				}
				return fmt.Errorf("回传测速结果失败: %w", err)
			}
		}
	}
}

func runJob(ctx context.Context, next job, runner mihomo.Runner, private map[netip.Addr]bool) ([]result, error) {
	switch next.Method {
	case "", methodProxy:
		return performJob(ctx, next.Targets, methodProxy, runner.Measure, private)
	case methodTCP, methodICMP:
		return performJob(ctx, next.Targets, next.Method, func(ctx context.Context, proxies []map[string]any) ([]mihomo.Reading, error) {
			return measureEndpoints(ctx, next.Method, proxies)
		}, private)
	case methodDownload, methodMulti:
		if len(next.Targets) != 1 {
			return nil, errors.New("每次只对一个节点进行下载测速")
		}
		streams := 1
		if next.Method == methodMulti {
			streams = 8
		}
		return performJob(ctx, next.Targets, next.Method, func(ctx context.Context, proxies []map[string]any) ([]mihomo.Reading, error) {
			return runner.MeasureDownload(ctx, proxies, streams, next.DownloadBytes)
		}, private)
	default:
		return nil, errors.New("未知的测速方式")
	}
}
