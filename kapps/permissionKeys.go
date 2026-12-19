package kapps

// PermissionKeyPrefix is the data-trie prefix of an account's non-ed25519 permission public keys
// (PQSignaturesV1, KLC-2925). It starts with ProtectedKLVKeyPrefix, so no contract can write it.
const PermissionKeyPrefix = ProtectedKLVKeyPrefix + "-PQKEY/"

// PermissionKeyStorageKey is the data-trie key a permission public key is stored under: the
// prefix followed by the key id. Registration writes it and signature verification reads it.
func PermissionKeyStorageKey(keyID []byte) []byte {
	key := make([]byte, 0, len(PermissionKeyPrefix)+len(keyID))
	key = append(key, PermissionKeyPrefix...)
	return append(key, keyID...)
}
