package kapps

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPermissionKeyStorageKey_IsUnderAProtectedPrefix(t *testing.T) {
	t.Parallel()

	id := bytes.Repeat([]byte{1}, 32)
	key := PermissionKeyStorageKey(id)
	assert.True(t, bytes.HasPrefix(key, []byte(ProtectedKLVKeyPrefix)), "contracts can't write it")
	assert.Equal(t, "KLV-PQKEY/", string(key[:10]))
	assert.Equal(t, PermissionKeyPrefix, ProtectedKLVKeyPrefix+"-PQKEY"+Sp)
	assert.Equal(t, id, key[10:])
	assert.Len(t, key, cap(key), "a write appending to it can't touch another key")
}
