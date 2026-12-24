package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type NativeAttachmentFile struct {
	DownloadURL string `json:"download_url"`
	FileID      string `json:"file_id"`
	MIMEType    string `json:"mime_type,omitempty"`
	FileName    string `json:"file_name,omitempty"`
}

// AttachmentImportInput is the validated native file object that
// file_transfer(action=import) hands to importAttachmentFile.
type AttachmentImportInput struct {
	File NativeAttachmentFile `json:"file"`
	Path string               `json:"path"`
}

type AttachmentImportOutput struct {
	ImportOutput
	MimeType string `json:"mimeType,omitempty"`
}

var errFileDownloadURL = errors.New("attachment must use a public HTTPS download URL")

var globalDownloadIPv6 = netip.MustParsePrefix("2000::/3")

var reservedDownloadNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicDownloadIP(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	if ip.Is6() && !globalDownloadIPv6.Contains(ip) {
		return false
	}
	for _, network := range reservedDownloadNetworks {
		if network.Contains(ip) {
			return false
		}
	}
	return true
}

func validateAttachmentURL(u *url.URL) error {
	if u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Hostname() == "" ||
		(u.Port() != "" && u.Port() != "443") {
		return errFileDownloadURL
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil && !publicDownloadIP(ip) {
		return errFileDownloadURL
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errFileDownloadURL
	}
	return nil
}

var attachmentHTTP = &http.Client{
	Timeout: 2 * time.Minute,
	Transport: &http.Transport{
		// Check the resolved address on each dial. Never use ambient proxies.
		DialContext: (&net.Dialer{Timeout: 15 * time.Second, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errFileDownloadURL
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !publicDownloadIP(ip) {
				return errFileDownloadURL
			}
			return nil
		}}).DialContext,
		TLSHandshakeTimeout:    15 * time.Second,
		IdleConnTimeout:        30 * time.Second,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many attachment redirects")
		}
		req.Header.Del("Referer")
		return validateAttachmentURL(req.URL)
	},
}

func (a *App) importAttachmentFile(ctx context.Context, in AttachmentImportInput, client *http.Client) (AttachmentImportOutput, error) {
	file := in.File
	if strings.TrimSpace(file.FileID) == "" || len(file.FileID) > 512 || strings.ContainsFunc(file.FileID, unicode.IsControl) ||
		len(file.FileName) > 1024 || len(file.MIMEType) > 255 || strings.ContainsFunc(file.MIMEType, unicode.IsControl) {
		return AttachmentImportOutput{}, errors.New("invalid attachment metadata")
	}
	if len(file.DownloadURL) > 16384 {
		return AttachmentImportOutput{}, errFileDownloadURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.DownloadURL, nil)
	if err != nil || validateAttachmentURL(req.URL) != nil {
		return AttachmentImportOutput{}, errFileDownloadURL
	}
	cfg := a.config.Get()
	target, err := resolveConfigPath(cfg, in.Path)
	if err != nil || strings.TrimSpace(in.Path) == "" || uploadPathNamesDirectory(in.Path) ||
		target == filepath.Clean(cfg.WorkRoot) || target == cfg.defaultWorkdir() {
		return AttachmentImportOutput{}, errors.New("attachment destination must be a new workspace file")
	}
	root, err := os.OpenRoot(cfg.WorkRoot)
	if err != nil {
		return AttachmentImportOutput{}, err
	}
	defer root.Close()
	rel, err := filepath.Rel(cfg.WorkRoot, target)
	if err != nil {
		return AttachmentImportOutput{}, err
	}
	if _, err := root.Lstat(rel); !errors.Is(err, os.ErrNotExist) {
		return AttachmentImportOutput{}, errors.New("attachment destination exists or is inaccessible")
	}
	resp, err := client.Do(req)
	if err != nil {
		// http.Client errors may include the signed URL.
		if errors.Is(err, errFileDownloadURL) {
			return AttachmentImportOutput{}, errFileDownloadURL
		}
		return AttachmentImportOutput{}, errors.New("attachment download failed or expired")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return AttachmentImportOutput{}, fmt.Errorf("attachment download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > cfg.MaxFileBytes {
		return AttachmentImportOutput{}, errors.New("attachment exceeds the file size limit")
	}
	dir, name := filepath.Split(rel)
	dir = filepath.Clean(dir)
	if err := root.MkdirAll(dir, 0700); err != nil {
		return AttachmentImportOutput{}, err
	}
	parent, err := root.OpenRoot(dir)
	if err != nil {
		return AttachmentImportOutput{}, err
	}
	defer parent.Close()
	hash := sha256.New()
	var n int64
	staged, err := stageRootFile(parent, ".amg-attachment-", 0600, func(f *os.File) error {
		var copyErr error
		n, copyErr = io.Copy(io.MultiWriter(f, hash), io.LimitReader(resp.Body, cfg.MaxFileBytes+1))
		if copyErr != nil || n > cfg.MaxFileBytes || (resp.ContentLength >= 0 && n != resp.ContentLength) {
			return errors.New("attachment download incomplete or above the file size limit")
		}
		return ctx.Err()
	})
	if err != nil {
		return AttachmentImportOutput{}, err
	}
	if err := commitTransferFile(parent, staged, name, false); err != nil {
		_ = parent.Remove(staged)
		return AttachmentImportOutput{}, err
	}
	// Audit the import source by host only. The signed download_url carries a
	// credential in its query, so it is never logged.
	host := req.URL.Hostname()
	if resp.Request != nil && resp.Request.URL != nil {
		host = resp.Request.URL.Hostname()
	}
	logEvent(a.requestLogger, slog.LevelInfo, eventFileImport,
		slog.String("host", host),
		slog.String("path", in.Path),
		slog.Int64("bytes", n),
	)
	mimeType := file.MIMEType
	if mimeType == "" {
		mimeType = resp.Header.Get("Content-Type")
	}
	return AttachmentImportOutput{ImportOutput: ImportOutput{
		Path: in.Path, Bytes: n, Sha256: "sha256:" + hex.EncodeToString(hash.Sum(nil)), Source: "openai_file",
	}, MimeType: mimeType}, nil
}
