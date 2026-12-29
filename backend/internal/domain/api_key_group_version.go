package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// GroupVersion 只覆盖主组、有序绑定与倍率上限。计费、改名或翻译不影响版本。
func (k *APIKey) GroupVersion() string {
	if k == nil {
		return ""
	}
	var b strings.Builder
	_, _ = b.WriteString("group_id=")
	if k.GroupID == nil {
		_, _ = b.WriteString("nil")
	} else {
		_, _ = b.WriteString(strconv.FormatInt(*k.GroupID, 10))
	}
	_, _ = b.WriteString(";bindings=")
	bindings := k.GroupBindings
	if len(bindings) == 0 && k.GroupID != nil && *k.GroupID > 0 {
		// 兼容只有 group_id 的历史单组记录，与仓储读出的单绑定语义相同。
		bindings = []APIKeyRuntimeGroupBinding{{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: *k.GroupID}}}
	}
	for i, binding := range bindings {
		if i > 0 {
			_ = b.WriteByte('|')
		}
		_, _ = b.WriteString(strconv.FormatInt(binding.GroupID, 10))
		_ = b.WriteByte(':')
		if binding.MaxRateMultiplier == nil {
			_, _ = b.WriteString("nil")
		} else {
			_, _ = b.WriteString(strconv.FormatFloat(*binding.MaxRateMultiplier, 'g', -1, 64))
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "v1:" + hex.EncodeToString(sum[:])
}

// ExpectGroupVersion 先校验编辑器打开时的版本，再记录服务读取的版本。
// 老客户端未提交版本时，仓储仍可拦截本次读取到写入之间的并发改组。
func (k *APIKey) ExpectGroupVersion(expected *string) error {
	if k == nil {
		return ErrAPIKeyNotFound
	}
	current := k.GroupVersion()
	if expected != nil && *expected != current {
		return ErrAPIKeyGroupConflict
	}
	k.GroupWriteVersion = current
	return nil
}
