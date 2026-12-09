package service

import (
	"errors"
	"strings"
	"testing"
)

// TestValidateVolumeRemovalInUse TR-10.1：RefCount>0 且 force=false 必须拒绝，错误信息含引用数量。
func TestValidateVolumeRemovalInUse(t *testing.T) {
	err := validateVolumeRemoval(3, false)
	if !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("引用中且非强制删除应返回 ErrVolumeInUse，got %v", err)
	}
	if !strings.Contains(err.Error(), "3") {
		t.Fatalf("错误信息应包含引用容器数 3，got %q", err.Error())
	}
}

// TestValidateVolumeRemovalForce 强制删除跳过引用拦截。
func TestValidateVolumeRemovalForce(t *testing.T) {
	if err := validateVolumeRemoval(3, true); err != nil {
		t.Fatalf("force=true 应跳过前置拦截，got %v", err)
	}
}

// TestValidateVolumeRemovalFree 无引用卷普通删除放行。
func TestValidateVolumeRemovalFree(t *testing.T) {
	if err := validateVolumeRemoval(0, false); err != nil {
		t.Fatalf("无引用卷应允许删除，got %v", err)
	}
}

// TestValidateVolumeRemovalUnknownRef 引用计数不可得（-1）时不前置拦截，交由 daemon 裁决。
func TestValidateVolumeRemovalUnknownRef(t *testing.T) {
	if err := validateVolumeRemoval(-1, false); err != nil {
		t.Fatalf("RefCount=-1（不可得）不应在服务层拦截，got %v", err)
	}
}

// TestNormalizeCreateVolumeInput 驱动缺省 local、名称与驱动去空白；名称允许留空（daemon 自动生成）。
func TestNormalizeCreateVolumeInput(t *testing.T) {
	t.Run("空驱动默认 local", func(t *testing.T) {
		got := normalizeCreateVolumeInput(CreateVolumeInput{Name: "  v1  "})
		if got.Name != "v1" {
			t.Fatalf("名称应 trim，got %q", got.Name)
		}
		if got.Driver != "local" {
			t.Fatalf("空驱动应默认 local，got %q", got.Driver)
		}
	})
	t.Run("空名称合法", func(t *testing.T) {
		got := normalizeCreateVolumeInput(CreateVolumeInput{})
		if got.Name != "" {
			t.Fatalf("空名称应保留以交给 daemon 生成，got %q", got.Name)
		}
		if got.Driver != "local" {
			t.Fatalf("驱动应默认 local，got %q", got.Driver)
		}
	})
	t.Run("显式驱动保留", func(t *testing.T) {
		got := normalizeCreateVolumeInput(CreateVolumeInput{Name: "nfs-vol", Driver: " nfs "})
		if got.Driver != "nfs" {
			t.Fatalf("显式驱动应 trim 后保留，got %q", got.Driver)
		}
	})
}
