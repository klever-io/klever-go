package trie

import (
	"bytes"
	"encoding/hex"
	"fmt"

	"github.com/klever-io/klever-go/crypto/hashing"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/tools/marshal"
)

// NodeReader reads the encoded trie nodes, by hash
type NodeReader interface {
	Get(key []byte) ([]byte, error)
}

// StoredNode is a trie node as it is stored: its hash and its encoded bytes. LeafValue is set only for a leaf
type StoredNode struct {
	Hash      []byte
	Encoded   []byte
	IsLeaf    bool
	LeafValue []byte
}

// WalkStoredNodes calls onNode for every node reachable from rootHash, parents first. Each node is hashed
// and must match the hash it was reached by. A node skip returns true for is neither read nor descended into.
// It holds only the path to the current node in memory, and never writes.
func WalkStoredNodes(
	rootHash []byte,
	reader NodeReader,
	marshalizer marshal.Marshalizer,
	hasher hashing.Hasher,
	skip func(hash []byte) bool,
	onNode func(n StoredNode) error,
) error {
	if check.IfNil(marshalizer) {
		return ErrNilMarshalizer
	}
	if check.IfNil(hasher) {
		return ErrNilHasher
	}
	if emptyTrie(rootHash) {
		return nil
	}

	pending := [][]byte{rootHash}
	for len(pending) > 0 {
		hash := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if skip(hash) {
			continue
		}

		encoded, err := reader.Get(hash)
		if err != nil {
			return fmt.Errorf("trie node %s: %w", hex.EncodeToString(hash), err)
		}
		if !bytes.Equal(hasher.Compute(string(encoded)), hash) {
			return fmt.Errorf("trie node %s: %w", hex.EncodeToString(hash), ErrNodeHashMismatch)
		}

		decoded, err := decodeNode(encoded, marshalizer, hasher)
		if err != nil {
			return fmt.Errorf("trie node %s: %w", hex.EncodeToString(hash), err)
		}

		stored := StoredNode{Hash: hash, Encoded: encoded}
		switch n := decoded.(type) {
		case *branchNode:
			for i := len(n.EncodedChildren) - 1; i >= 0; i-- {
				if len(n.EncodedChildren[i]) > 0 {
					pending = append(pending, n.EncodedChildren[i])
				}
			}
		case *extensionNode:
			pending = append(pending, n.EncodedChild)
		case *leafNode:
			stored.IsLeaf = true
			stored.LeafValue = n.Value
		}

		err = onNode(stored)
		if err != nil {
			return err
		}
	}

	return nil
}
