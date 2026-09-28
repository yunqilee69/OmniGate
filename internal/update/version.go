// Package update 实现版本自检与自更新：查询 GitHub 最新 Release、比较版本、
// 下载归档并校验 sha256 后替换可执行文件（npm 安装则走 npm 全局升级）。
package update

import (
	"fmt"
	"strconv"
	"strings"
)

// semver 只覆盖本仓库实际出现的形态：vMAJOR.MINOR.PATCH 与可选 -pre 后缀
// （goreleaser 直接用 git tag，如 v0.7.2、v1.0.0-rc1）。不足三段按补零处理（v1、v1.2）。
type semver struct {
	major, minor, patch int
	pre                 string
}

func parseSemver(s string) (semver, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if s == "" {
		return semver{}, false
	}

	core, pre := s, ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		core, pre = s[:i], s[i+1:]
		// 形如 "1.0.0-" 的空后缀不是合法版本，拒绝而不是当正式版
		if pre == "" {
			return semver{}, false
		}
	}
	if core == "" {
		return semver{}, false
	}

	parts := strings.Split(core, ".")
	if len(parts) > 3 {
		return semver{}, false
	}
	var nums [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}, false
		}
		nums[i] = n
	}
	return semver{major: nums[0], minor: nums[1], patch: nums[2], pre: pre}, true
}

// compareSemver 返回 -1 / 0 / 1。预发布版本小于同号正式版（1.0.0-rc1 < 1.0.0）；
// 两个预发布版本之间不比较（视为相等），避免 rc/beta 期间反复提示更新。
func compareSemver(a, b semver) int {
	for _, d := range [...]int{a.major - b.major, a.minor - b.minor, a.patch - b.patch} {
		switch {
		case d > 0:
			return 1
		case d < 0:
			return -1
		}
	}
	switch {
	case a.pre == "" && b.pre != "":
		return 1
	case a.pre != "" && b.pre == "":
		return -1
	}
	return 0
}

// IsNewer 判断 latest 是否比 current 更新。
//
// 任一侧不可解析（例如本地 `go build` 的 "dev"、goreleaser snapshot 的 "0.7.3-next"）
// 时一律返回 false：开发构建不该被"有新版本"的红点常驻骚扰。
func IsNewer(current, latest string) bool {
	cur, ok1 := parseSemver(current)
	lat, ok2 := parseSemver(latest)
	if !ok1 || !ok2 {
		return false
	}
	return compareSemver(lat, cur) > 0
}

// normVersion 去掉 tag 的前导 v，得到 goreleaser 归档名里的版本串（v0.7.2 → 0.7.2）。
func normVersion(tag string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(tag), "v"), "V")
}

// tagSegment 还原成发布路径要用的 tag 原文（0.7.2 → v0.7.2）。
// 与 normVersion 相对：归档文件名用不带 v 的版本号，GitHub /releases/download/<tag>/
// 与 /releases/tag/<tag> 则必须用带 v 的 tag 原文（本仓库 tag 一律 v 前缀）。
// 空串原样返回，便于调用方保留"未解析出 tag"的语义。
func tagSegment(tag string) string {
	if strings.TrimSpace(tag) == "" {
		return ""
	}
	return "v" + normVersion(tag)
}

// assetName 拼出当前平台的归档名，必须与 .goreleaser.yaml 的 name_template 一致：
// omnigate-<ver>-<os>-<arch>.tar.gz（ver 不带 v，ProjectName 固定小写）。
func assetName(tag, goos, goarch string) string {
	return fmt.Sprintf("omnigate-%s-%s-%s.tar.gz", normVersion(tag), goos, goarch)
}

// checksumName 拼出校验和文件名（goreleaser checksum.name_template，下划线分隔）。
func checksumName(tag string) string {
	return fmt.Sprintf("omnigate_%s_checksums.txt", normVersion(tag))
}

// binaryName 返回归档内可执行文件名（Windows 带 .exe）。
func binaryName(goos string) string {
	if goos == "windows" {
		return "omnigate.exe"
	}
	return "omnigate"
}
