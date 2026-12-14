package leveldb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/syndtr/goleveldb/leveldb/storage"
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

// errJournalDamaged signals a journal damaged before its last record
var errJournalDamaged = errors.New("the journal is damaged before its last record")

// tornJournalStorage hands goleveldb the journals it replays without their torn last record, so the
// open stays strict about every record before it. goleveldb opens only the journals it replays, so a
// journal it ignores, such as an obsolete one, is never checked. Nothing is written: the journal is
// read into memory and the shortened copy is served from there.
type tornJournalStorage struct {
	storage.Storage
	path string
}

// Open checks a journal before goleveldb replays it. A journal damaged before its last record is
// refused, and a journal whose last record was cut short, the way a crash or a power loss leaves it,
// is served without that record, as the node itself drops it when it reopens the database.
func (s *tornJournalStorage) Open(fd storage.FileDesc) (storage.Reader, error) {
	reader, err := s.Storage.Open(fd)
	if err != nil || fd.Type != storage.TypeJournal {
		return reader, err
	}

	data, err := io.ReadAll(reader)
	errClose := reader.Close()
	if err != nil {
		return nil, err
	}
	if errClose != nil {
		return nil, errClose
	}

	whole, err := journalWholeLength(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, fd)
	}
	if whole < len(data) {
		log.Warn("read-only open: a journal ends in a record cut short, that record is dropped",
			"path", s.path, "journal", fd.String(), "dropped bytes", len(data)-whole)
	}

	return memoryReader{Reader: bytes.NewReader(data[:whole])}, nil
}

// memoryReader serves a journal read into memory
type memoryReader struct {
	*bytes.Reader
}

// Close does nothing: the journal is in memory
func (memoryReader) Close() error {
	return nil
}

// journalWholeLength walks the chunks of one journal and returns the length of its whole records.
// Damage that runs to the end of the file is a torn last record: a header or a payload cut short, a
// last chunk whose checksum fails, even when zeros follow it, a tail of zeros, or a record whose
// last chunk is missing. The
// length then stops where that record starts. Any other damage is followed by data and is an error.
func journalWholeLength(data []byte) (int, error) {
	size := len(data)
	offset := 0
	recordStart := 0
	inRecord := false

	for offset < size {
		blockEnd := (offset/journalBlockSize + 1) * journalBlockSize
		if blockEnd-offset < journalHeaderSize {
			// too little room for a header: the writer padded the rest of the block
			offset = blockEnd
			continue
		}
		end, torn, err := checkJournalChunk(data, offset, blockEnd)
		if err != nil {
			return 0, err
		}
		if !inRecord {
			recordStart = offset
		}
		if torn {
			return recordStart, nil
		}

		inRecord, err = nextJournalState(inRecord, data[offset+6])
		if err != nil {
			return 0, journalDamage(offset, err.Error())
		}
		offset = end
	}

	if inRecord {
		return recordStart, nil
	}

	return size, nil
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
		// only zeros after it: a filesystem that extends the file before writing its data leaves
		// the record cut short and the rest zero, so the declared length fits in the file
		if allZero(data[end:]) {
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
