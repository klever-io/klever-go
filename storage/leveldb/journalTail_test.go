package leveldb

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/syndtr/goleveldb/leveldb/journal"
	"github.com/syndtr/goleveldb/leveldb/util"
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

// journalChunk builds one chunk of chunkType holding payload, with a valid checksum, so a test can
// put chunks in an order the goleveldb writer never produces
func journalChunk(chunkType byte, payload []byte) []byte {
	chunk := make([]byte, journalHeaderSize, journalHeaderSize+len(payload))
	chunk[6] = chunkType
	chunk = append(chunk, payload...)
	binary.LittleEndian.PutUint16(chunk[4:6], uint16(len(payload)))
	binary.LittleEndian.PutUint32(chunk[0:4], util.NewCRC(chunk[6:]).Value())

	return chunk
}

func TestJournalEndsTorn(t *testing.T) {
	t.Parallel()

	small := [][]byte{[]byte("record-1"), []byte("record-2"), []byte("record-3")}
	// a record larger than a block is split into a first, middle and last chunk
	large := bytes.Repeat([]byte("x"), 2*journalBlockSize+100)
	clean := writeJournal(t, small...)
	spanning := writeJournal(t, []byte("record-1"), large)
	// the first record leaves 3 bytes at the end of the first block, too few for a header, so the
	// writer pads them with zeros and starts the next record in the second block
	padded := writeJournal(t, bytes.Repeat([]byte("p"), journalBlockSize-journalHeaderSize-3), []byte("record-2"))
	// a header whose length runs past the end of its block, followed by more data
	overflowing := append(journalChunk(journalFullChunk, []byte("record-1"))[:journalHeaderSize:journalHeaderSize], bytes.Repeat([]byte("y"), 2*journalBlockSize)...)
	binary.LittleEndian.PutUint16(overflowing[4:6], 0xffff)
	chunks := func(parts ...[]byte) []byte {
		return bytes.Join(parts, nil)
	}
	full := journalChunk(journalFullChunk, []byte("record"))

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
		{name: "whole journal with a padded block", data: padded},
		{name: "journal ending in the padding of a block", data: padded[:journalBlockSize-1]},
		{name: "last payload cut short", data: clean[:len(clean)-3], torn: true},
		{name: "last header cut short", data: clean[:len(clean)-len("record-3")-journalHeaderSize+3], torn: true},
		{name: "zeros after the last record", data: append(append([]byte(nil), clean...), make([]byte, 64)...), torn: true},
		{name: "last chunk fails its checksum", data: flip(clean, len(clean)-1), torn: true},
		{name: "record across blocks missing its last chunk", data: spanning[:2*journalBlockSize], torn: true},
		{name: "first record fails its checksum", data: flip(clean, journalHeaderSize+1), damaged: true},
		{name: "chunk of an invalid type with a valid checksum", data: chunks(journalChunk(9, []byte("a")), full), damaged: true},
		{name: "middle chunk without a first chunk", data: chunks(journalChunk(journalMiddleChunk, []byte("a")), full), damaged: true},
		{name: "last chunk without a first chunk", data: chunks(journalChunk(journalLastChunk, []byte("a")), full), damaged: true},
		{name: "full chunk inside an open record", data: chunks(journalChunk(journalFirstChunk, []byte("a")), full, full), damaged: true},
		{name: "first chunk inside an open record", data: chunks(journalChunk(journalFirstChunk, []byte("a")), journalChunk(journalFirstChunk, []byte("b")), full), damaged: true},
		{name: "chunk length runs past its block", data: overflowing, damaged: true},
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

	_, err := journalsEndTorn(filepath.Join(t.TempDir(), "missing"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Every journal of the database is checked, not only the last one, and a path holding pattern
// characters is read as it is.
func TestJournalsEndTorn_ChecksEveryJournal(t *testing.T) {
	t.Parallel()

	clean := writeJournal(t, []byte("record-1"), []byte("record-2"))
	torn := clean[:len(clean)-3]
	damaged := append([]byte(nil), clean...)
	damaged[journalHeaderSize+1] ^= 0xff

	writeDir := func(first []byte, second []byte) string {
		dir := filepath.Join(t.TempDir(), "backup [x")
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "000001.log"), first, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "000002.log"), second, 0o600))
		// files that are not journals are not read as journals
		require.NoError(t, os.WriteFile(filepath.Join(dir, "LOG"), damaged, 0o600))
		require.NoError(t, os.Mkdir(filepath.Join(dir, "000003.log"), 0o700))
		return dir
	}

	endsTorn, err := journalsEndTorn(writeDir(clean, clean))
	require.NoError(t, err)
	require.False(t, endsTorn)

	endsTorn, err = journalsEndTorn(writeDir(torn, clean))
	require.NoError(t, err)
	require.True(t, endsTorn, "the first journal ends torn")

	_, err = journalsEndTorn(writeDir(damaged, clean))
	require.ErrorIs(t, err, errJournalDamaged)
	require.ErrorContains(t, err, "000001.log")
}
