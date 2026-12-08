package leveldb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/syndtr/goleveldb/leveldb/util"
)

// The layout of a LevelDB journal (goleveldb leveldb/journal): 32 KiB blocks of chunks, each a
// 7-byte header (checksum, length, type) and its payload. A record is one full chunk, or a first
// chunk, any middle chunks and a last chunk.
const (
	journalBlockSize  = 32 * 1024
	journalHeaderSize = 7

	journalFullChunk   = 1
	journalFirstChunk  = 2
	journalMiddleChunk = 3
	journalLastChunk   = 4
)

// journalSuffix ends the name of every journal file of a LevelDB database
const journalSuffix = ".log"

// errJournalDamaged signals a journal damaged before its last record
var errJournalDamaged = errors.New("the journal is damaged before its last record")

// journalsEndTorn checks every journal of the LevelDB database at path without writing to it. It
// returns true when a journal ends in a record cut short, the way a crash or a power loss leaves it,
// and an error when a journal is damaged anywhere before its last record. The directory is listed
// rather than matched with a pattern, so a path holding pattern characters such as [ is read as is.
func journalsEndTorn(path string) (bool, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}

	torn := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), journalSuffix) {
			continue
		}

		journal := filepath.Join(path, entry.Name())
		data, errRead := os.ReadFile(journal) // #nosec G304 -- a journal of the database being opened
		if errRead != nil {
			return false, errRead
		}

		endsTorn, errCheck := journalEndsTorn(data)
		if errCheck != nil {
			return false, fmt.Errorf("%w: %s", errCheck, entry.Name())
		}
		torn = torn || endsTorn
	}

	return torn, nil
}

// journalEndsTorn walks the chunks of one journal. Damage that runs to the end of the file is a torn
// last record: a header or a payload cut short, a last chunk whose checksum fails, a tail of zeros,
// or a record whose last chunk is missing. Any other damage is followed by data and is an error.
func journalEndsTorn(data []byte) (bool, error) {
	size := len(data)
	offset := 0
	inRecord := false

	for offset < size {
		blockEnd := (offset/journalBlockSize + 1) * journalBlockSize
		if blockEnd-offset < journalHeaderSize {
			// too little room for a header: the writer padded the rest of the block
			offset = blockEnd
			continue
		}
		end, torn, err := checkJournalChunk(data, offset, blockEnd)
		if torn || err != nil {
			return torn, err
		}

		inRecord, err = nextJournalState(inRecord, data[offset+6])
		if err != nil {
			return false, journalDamage(offset, err.Error())
		}
		offset = end
	}

	return inRecord, nil
}

// checkJournalChunk checks the chunk at offset, in the block that ends at blockEnd. It returns where
// the chunk ends, true when the journal ends torn at this chunk, and an error when the chunk is
// damaged and more data follows it.
func checkJournalChunk(data []byte, offset int, blockEnd int) (int, bool, error) {
	size := len(data)
	if allZero(data[offset:]) || offset+journalHeaderSize > size {
		return 0, true, nil
	}

	checksum := binary.LittleEndian.Uint32(data[offset : offset+4])
	length := int(binary.LittleEndian.Uint16(data[offset+4 : offset+6]))
	end := offset + journalHeaderSize + length
	if end > blockEnd {
		return 0, false, journalDamage(offset, "chunk length overflows block")
	}
	if end > size {
		return 0, true, nil
	}
	if checksum != util.NewCRC(data[offset+6:end]).Value() {
		if end == size {
			return 0, true, nil
		}
		return 0, false, journalDamage(offset, "checksum mismatch")
	}

	return end, false, nil
}

// nextJournalState returns whether a record is still open after a chunk of chunkType
func nextJournalState(inRecord bool, chunkType byte) (bool, error) {
	switch chunkType {
	case journalFullChunk:
		if inRecord {
			return false, errors.New("missing chunk part")
		}
		return false, nil
	case journalFirstChunk:
		if inRecord {
			return false, errors.New("missing chunk part")
		}
		return true, nil
	case journalMiddleChunk:
		if !inRecord {
			return false, errors.New("orphan chunk")
		}
		return true, nil
	case journalLastChunk:
		if !inRecord {
			return false, errors.New("orphan chunk")
		}
		return false, nil
	default:
		return false, fmt.Errorf("invalid chunk type %#x", chunkType)
	}
}

func journalDamage(offset int, reason string) error {
	return fmt.Errorf("%w: %s at offset %d", errJournalDamaged, reason, offset)
}

func allZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}

	return true
}
