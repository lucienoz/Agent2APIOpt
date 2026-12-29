package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Version is a small semver implementation covering the tags published by
// Agent2API (for example v3.7.7 and v3.8.0-beta.1). Build metadata is ignored.
type Version struct {
	Major uint64
	Minor uint64
	Patch uint64
	Pre   []string
}

func ParseVersion(raw string) (Version, error) {
	var v Version
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if s == "" {
		return v, errors.New("版本号为空")
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	core := s
	prePart := ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		core = s[:i]
		prePart = s[i+1:]
		if prePart == "" {
			return v, fmt.Errorf("无效的预发布版本: %q", raw)
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("无效的版本号: %q", raw)
	}
	nums := make([]uint64, 3)
	for i, p := range parts {
		if p == "" {
			return v, fmt.Errorf("无效的版本号: %q", raw)
		}
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return v, fmt.Errorf("无效的版本号: %q", raw)
		}
		nums[i] = n
	}
	v.Major, v.Minor, v.Patch = nums[0], nums[1], nums[2]
	if prePart != "" {
		for _, id := range strings.Split(prePart, ".") {
			if id == "" {
				return v, fmt.Errorf("无效的预发布版本: %q", raw)
			}
			for _, r := range id {
				if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-') {
					return v, fmt.Errorf("无效的预发布版本: %q", raw)
				}
			}
			v.Pre = append(v.Pre, id)
		}
	}
	return v, nil
}

func (v Version) IsPrerelease() bool { return len(v.Pre) > 0 }

func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}

func comparePrerelease(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	if len(a) == 0 {
		return 1
	}
	if len(b) == 0 {
		return -1
	}
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		ai, aNum := a[i], isNumericID(a[i])
		bi, bNum := b[i], isNumericID(b[i])
		switch {
		case aNum && bNum:
			if c := compareNumericString(ai, bi); c != 0 {
				return c
			}
		case aNum && !bNum:
			return -1
		case !aNum && bNum:
			return 1
		default:
			if ai < bi {
				return -1
			}
			if ai > bi {
				return 1
			}
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	default:
		return 0
	}
}

func isNumericID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func compareNumericString(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func CompareVersions(a, b Version) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	return comparePrerelease(a.Pre, b.Pre)
}
