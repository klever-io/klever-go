package leveldb

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/syndtr/goleveldb/leveldb/journal"
)

// writeJournal builds a journal the way goleveldb writes one, a record per payload
func writeJournal(t *testing.T, payloads ...[]byte) []byte {
	t.Helper()

	buf := &bytes.Buffer{}
	writer := journal.NewWriter(buf)
	for _, payload := range payloads {
		recordWriter, err := writer.Next()
		require.NoError(t, err)
		_, err = recordWriter.Write(payload)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())

	return buf.Bytes()
}

func TestJournalEndsTorn(t *testing.T) {
	t.Parallel()

	small := [][]byte{[]byte("record-1"), []byte("record-2"), []byte("record-3")}
	// a record larger than a block is split into a first, middle and last chunk
	large := bytes.Repeat([]byte("x"), 2*journalBlockSize+100)
	clean := writeJournal(t, small...)
	spanning := writeJournal(t, []byte("record-1"), large)

	flip := func(data []byte, at int) []byte {
		damaged := append([]byte(nil), data...)
		damaged[at] ^= 0xff
		return damaged
	}

	for _, tc := range []struct {
		name    string
		data    []byte
		torn    bool
		damaged bool
	}{
		{name: "empty journal", data: nil},
		{name: "whole journal", data: clean},
		{name: "whole journal with a record across blocks", data: spanning},
		{name: "last payload cut short", data: clean[:len(clean)-3], torn: true},
		{name: "last header cut short", data: clean[:len(clean)-len("record-3")-journalHeaderSize+3], torn: true},
		{name: "zeros after the last record", data: append(append([]byte(nil), clean...), make([]byte, 64)...), torn: true},
		{name: "last chunk fails its checksum", data: flip(clean, len(clean)-1), torn: true},
		{name: "record across blocks missing its last chunk", data: spanning[:2*journalBlockSize], torn: true},
		{name: "first record fails its checksum", data: flip(clean, journalHeaderSize+1), damaged: true},
		{name: "first record has an invalid type", data: flip(clean, 6), damaged: true},
		{name: "middle chunk of a record across blocks is damaged", data: flip(spanning, journalBlockSize+journalHeaderSize+1), damaged: true},
		{name: "damage followed by a torn tail", data: flip(clean[:len(clean)-3], journalHeaderSize+1), damaged: true},
	} {
		torn, err := journalEndsTorn(tc.data)
		if tc.damaged {
			require.ErrorIs(t, err, errJournalDamaged, tc.name)
			continue
		}
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.torn, torn, tc.name)
	}
}

func TestJournalsEndTorn_UnreadablePathFails(t *testing.T) {
	t.Parallel()

	_, err := journalsEndTorn("[")
	require.Error(t, err)
}
