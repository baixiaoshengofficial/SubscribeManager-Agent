package mihomo

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"subscribemanager-agent/internal/platform"
)

const maxArchive = 64 << 20
const maxExecutable = 80 << 20

var versionPattern = regexp.MustCompile(`\bv\d+\.\d+\.\d+\b`)

func RuntimeVersion(ctx context.Context, binary string) string {
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(check, binary, "-v").CombinedOutput()
	if err != nil {
		return ""
	}
	return versionPattern.FindString(string(output))
}

func executableName(target platform.Target) string {
	if target.OS == "windows" {
		return "mihomo.exe"
	}
	return "mihomo"
}

func Ensure(ctx context.Context, target platform.Target, override, dataDir string) (string, error) {
	if override != "" {
		return exec.LookPath(override)
	}
	name := executableName(target)
	dir := filepath.Join(dataDir, platform.CoreVersion)
	dest := filepath.Join(dir, name)
	if file, err := exec.LookPath(dest); err == nil {
		return file, nil
	}
	candidates := []string{name}
	if target.OpenWrt {
		candidates = append(candidates, "/etc/openclash/core/clash_meta")
	}
	var fallback string
	for _, candidate := range candidates {
		file, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		version := RuntimeVersion(ctx, file)
		if version == platform.CoreVersion {
			return file, nil
		}
		if version != "" && fallback == "" {
			fallback = file
		}
	}
	file, err := installManagedCore(ctx, target, dir, dest)
	if err != nil && fallback != "" && ctx.Err() == nil {
		return fallback, nil
	}
	return file, err
}

func installManagedCore(ctx context.Context, target platform.Target, dir, dest string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(dir, ".download-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	extension := ".gz"
	if target.OS == "windows" {
		extension = ".zip"
	}
	archive := filepath.Join(temp, "mihomo"+extension)
	url := fmt.Sprintf("https://github.com/MetaCubeX/mihomo/releases/download/%s/mihomo-%s-%s%s",
		platform.CoreVersion, target.CoreAsset, platform.CoreVersion, extension)
	if err := download(ctx, url, archive, target.SHA256); err != nil {
		return "", err
	}
	staged := filepath.Join(temp, filepath.Base(dest))
	if err := extract(archive, staged, extension); err != nil {
		return "", err
	}
	if err := os.Rename(staged, dest); err != nil {
		if existing, lookup := exec.LookPath(dest); lookup == nil {
			return existing, nil
		}
		return "", err
	}
	return dest, nil
}

func download(ctx context.Context, url, archive, expected string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Mihomo 下载失败，HTTP %d", res.StatusCode)
	}
	file, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(res.Body, maxArchive+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if n > maxArchive || hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("Mihomo 下载文件校验失败")
	}
	return nil
}

func extract(archive, dest, extension string) error {
	if extension == ".zip" {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer z.Close()
		for _, file := range z.File {
			name := strings.ToLower(filepath.Base(file.Name))
			if !file.Mode().IsRegular() || !strings.HasPrefix(name, "mihomo") || !strings.HasSuffix(name, ".exe") {
				continue
			}
			body, err := file.Open()
			if err != nil {
				return err
			}
			defer body.Close()
			return writeExecutable(dest, body)
		}
		return errors.New("Mihomo 压缩包缺少可执行文件")
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer reader.Close()
	return writeExecutable(dest, reader)
}

func writeExecutable(dest string, body io.Reader) error {
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	n, err := io.Copy(file, io.LimitReader(body, maxExecutable+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if n == 0 || n > maxExecutable {
		return errors.New("Mihomo 可执行文件大小无效")
	}
	return nil
}
