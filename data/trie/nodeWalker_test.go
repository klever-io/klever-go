package trie

import (
	"errors"
	"testing"

	"github.com/klever-io/klever-go/crypto/hashing/blake2b"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/require"
)

type mapReader map[string][]byte

func (m mapReader) Get(key []byte) ([]byte, error) {
	value, ok := m[string(key)]
	if !ok {
		return nil, errors.New("missing")
	}
	return value, nil
}

func (m mapReader) add(t *testing.T, collapsed interface{}, nodeType byte) []byte {
	encoded, err := (&marshal.ProtoMarshalizer{}).Marshal(collapsed)
	require.NoError(t, err)
	encoded = append(encoded, nodeType)
	hash := (&blake2b.Blake2b{}).Compute(string(encoded))
	m[string(hash)] = encoded
	return hash
}

func TestWalkStoredNodes(t *testing.T) {
	t.Parallel()

	reader := mapReader{}
	leafA := reader.add(t, &CollapsedLn{Key: []byte{1, 16}, Value: []byte("a")}, leaf)
	leafB := reader.add(t, &CollapsedLn{Key: []byte{2, 16}, Value: []byte("b")}, leaf)
	children := make([][]byte, nrOfChildren)
	children[0], children[16] = leafA, leafB
	branchHash := reader.add(t, &CollapsedBn{EncodedChildren: children}, branch)
	root := reader.add(t, &CollapsedEn{Key: []byte{3}, EncodedChild: branchHash}, extension)

	walk := func(reader NodeReader, skipped []byte) ([]string, []string, error) {
		var hashes, values []string
		err := WalkStoredNodes(root, reader, &marshal.ProtoMarshalizer{}, &blake2b.Blake2b{},
			func(hash []byte) bool { return string(hash) == string(skipped) },
			func(n StoredNode) error {
				hashes = append(hashes, string(n.Hash))
				if n.IsLeaf {
					values = append(values, string(n.LeafValue))
				}
				return nil
			})
		return hashes, values, err
	}

	hashes, values, err := walk(reader, nil)
	require.NoError(t, err)
	require.Equal(t, []string{string(root), string(branchHash), string(leafA), string(leafB)}, hashes)
	require.Equal(t, []string{"a", "b"}, values)

	_, values, err = walk(reader, leafA)
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, values)

	delete(reader, string(leafB))
	_, _, err = walk(reader, nil)
	require.ErrorContains(t, err, "missing")

	reader[string(leafB)] = reader[string(leafA)]
	_, _, err = walk(reader, nil)
	require.ErrorIs(t, err, ErrNodeHashMismatch)
}
