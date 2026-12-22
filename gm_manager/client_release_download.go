//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"time"

	"newadmin/internal/clientrelease"
)

func updateDirectURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("请填写公开的 HTTPS 更新包直链")
	}
	return u, nil
}

func dialUpdateZIP(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	resolved, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 12 * time.Second}
	shared := netip.MustParsePrefix("100.64.0.0/10")
	for _, addr := range resolved {
		ip := addr.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || shared.Contains(ip) {
			continue
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("没有可用的公网下载地址")
}

func downloadUpdateZIP(ctx context.Context, address string) (string, error) {
	location, err := updateDirectURL(address)
	if err != nil {
		return "", err
	}
	transport := &http.Transport{DialContext: dialUpdateZIP, DisableCompression: true,
		TLSHandshakeTimeout: 12 * time.Second, ResponseHeaderTimeout: 30 * time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("直链跳转过多")
		}
		_, err := updateDirectURL(req.URL.String())
		return err
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return "", errors.New("更新包请求格式无效")
	}
	request.Header.Set("Accept-Encoding", "identity")
	response, err := client.Do(request)
	if err != nil {
		return "", errors.New("无法下载 ZIP，请检查网盘直链和下载权限")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength == 0 || response.ContentLength > clientrelease.MaxZIP {
		return "", fmt.Errorf("网盘没有返回可用的 ZIP（HTTP %d）", response.StatusCode)
	}
	directory := localDataDirectory()
	if err = os.MkdirAll(directory, 0700); err != nil {
		return "", errors.New("无法创建管理后台的临时目录")
	}
	file, err := os.CreateTemp(directory, ".client-release-*.zip")
	if err != nil {
		return "", errors.New("无法创建临时验包文件")
	}
	name := file.Name()
	success := false
	defer func() {
		file.Close()
		if !success {
			os.Remove(name)
		}
	}()
	bytes, err := io.Copy(file, io.LimitReader(response.Body, clientrelease.MaxZIP+1))
	if err != nil || bytes <= 0 || bytes > clientrelease.MaxZIP || (response.ContentLength >= 0 && bytes != response.ContentLength) {
		return "", errors.New("ZIP 下载不完整或大小超限")
	}
	if err = file.Close(); err != nil {
		return "", errors.New("无法保存临时 ZIP")
	}
	success = true
	return name, nil
}
