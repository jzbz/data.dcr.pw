// Copyright (c) 2018-2021, The Decred developers
// Copyright (c) 2018, The dcrdata developers
// See LICENSE for details.

package stakedb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	bolt "go.etcd.io/bbolt"
)

// TicketPool contains the live ticket pool diffs (tickets in/out) between
// adjacent block heights in a chain. Diffs are applied in sequence by inserting
// and removing ticket hashes from a pool, represented as a map. A []PoolDiff
// stores these diffs, with a cursor pointing to the next unapplied diff. An
// on-disk database of diffs is maintained using bbolt.
type TicketPool struct {
	mtx    sync.RWMutex
	cursor int64
	tip    int64
	diffs  []PoolDiff
	pool   map[chainhash.Hash]struct{}
	diffDB *bolt.DB
}

// PoolDiff represents the tickets going in and out of the live ticket pool from
// one height to the next.
type PoolDiff struct {
	In  []chainhash.Hash
	Out []chainhash.Hash
}

var (
	metaBucket  = []byte("meta")
	diffsBucket = []byte("diffs")
	versionKey  = []byte("version")
)

const currentVersion uint32 = 1

func openBoltDB(dbPath string, readOnly bool) (*bolt.DB, error) {
	return bolt.Open(dbPath, 0600, &bolt.Options{
		Timeout:        5 * time.Second,
		ReadOnly:       readOnly,
		NoFreelistSync: true,
	})
}

func initBoltBuckets(db *bolt.DB) error {
	return db.Update(func(tx *bolt.Tx) error {
		mb, err := tx.CreateBucketIfNotExists(metaBucket)
		if err != nil {
			return err
		}
		if mb.Get(versionKey) == nil {
			var verB [4]byte
			binary.BigEndian.PutUint32(verB[:], currentVersion)
			if err := mb.Put(versionKey, verB[:]); err != nil {
				return err
			}
		}
		_, err = tx.CreateBucketIfNotExists(diffsBucket)
		return err
	})
}

func dbVersion(db *bolt.DB) (uint32, error) {
	var ver uint32
	err := db.View(func(tx *bolt.Tx) error {
		mb := tx.Bucket(metaBucket)
		if mb == nil {
			return errors.New("missing meta bucket in ticket pool DB")
		}
		v := mb.Get(versionKey)
		if v == nil {
			return errors.New("missing version key in ticket pool DB")
		}
		if len(v) != 4 {
			return fmt.Errorf("invalid version value size %d", len(v))
		}
		ver = binary.BigEndian.Uint32(v)
		return nil
	})
	return ver, err
}

// NewTicketPool constructs a TicketPool by opening the persistent bbolt diff
// db, loading all known diffs, and initializing the TicketPool values. If the
// default bbolt DB file does not exist yet and a legacy Badger directory is
// present in dataDir, it is automatically migrated in place to bbolt.
func NewTicketPool(dataDir, dbFile string) (tp *TicketPool, err error) {
	dbPath := filepath.Join(dataDir, dbFile)

	// Automatic one-time migration from legacy Badger ticket_pool.bdgr.
	if _, statErr := os.Stat(dbPath); errors.Is(statErr, os.ErrNotExist) && dbFile == DefaultTicketPoolDbFile {
		legacyPath := filepath.Join(dataDir, DefaultTicketPoolDbFolder)
		if lfi, lErr := os.Stat(legacyPath); lErr == nil && lfi.IsDir() {
			log.Infof("Migrating legacy Badger ticket pool DB (%s) to bbolt (%s)...",
				legacyPath, dbPath)
			n, migErr := migrateBadgerToBolt(legacyPath, dbPath)
			if migErr != nil {
				return nil, fmt.Errorf("failed migrating legacy Badger ticket pool DB: %w", migErr)
			}
			log.Infof("Successfully migrated %d ticket pool diffs to %s. "+
				"The legacy Badger directory (%s) is no longer used and may be removed.",
				n, dbPath, legacyPath)
		}
	}

	if parent := filepath.Dir(dbPath); parent != "" && parent != "." {
		if err = os.MkdirAll(parent, 0700); err != nil {
			return nil, fmt.Errorf("failed creating ticket pool DB directory: %w", err)
		}
	}

	db, err := openBoltDB(dbPath, false)
	if err != nil {
		return nil, fmt.Errorf("failed bbolt.Open: %w", err)
	}
	defer func() {
		if r := recover(); r != nil {
			_ = db.Close()
			panic(r)
		}
		if err != nil {
			_ = db.Close()
		}
	}()

	if err = initBoltBuckets(db); err != nil {
		return nil, fmt.Errorf("failed initializing ticket pool DB buckets: %w", err)
	}

	ver, err := dbVersion(db)
	if err != nil {
		return nil, err
	}
	if ver != currentVersion {
		return nil, fmt.Errorf("unsupported ticket pool db version %d", ver)
	}

	// Load all diffs
	log.Infof("Loading all ticket pool diffs from bbolt DB version %d...", ver)
	poolDiffs, _, err := LoadAllPoolDiffs(db)
	if err != nil {
		return nil, fmt.Errorf("failed LoadAllPoolDiffs: %w", err)
	}
	log.Infof("Successfully loaded %d ticket pool diffs", len(poolDiffs))

	// Construct TicketPool with loaded diffs and diff DB
	return &TicketPool{
		pool:   make(map[chainhash.Hash]struct{}),
		diffs:  poolDiffs,
		tip:    int64(len(poolDiffs)), // number of blocks connected over genesis
		diffDB: db,
	}, nil
}

// decodeDiff decodes and validates a binary-encoded PoolDiff value.
func decodeDiff(height uint64, v []byte) (PoolDiff, error) {
	hashReader := bytes.NewReader(v)

	// The value is an 8-byte In count, the In hashes, an 8-byte Out count, and
	// the Out hashes. Bound both counts by the value size before using them as
	// an offset or an allocation size.
	valLen := uint64(hashReader.Len())
	if valLen < 16 || (valLen-16)%chainhash.HashSize != 0 {
		return PoolDiff{}, fmt.Errorf("pool diff at height %d has invalid length %d", height, valLen)
	}
	numHashes := (valLen - 16) / chainhash.HashSize

	var inLenBytes [8]byte
	n, err := hashReader.Read(inLenBytes[:])
	if err != nil {
		return PoolDiff{}, fmt.Errorf("failed to read In length: %w", err)
	}
	if n != 8 {
		return PoolDiff{}, fmt.Errorf("failed to read 8-bytes of In length, got %d", n)
	}
	inLen := binary.BigEndian.Uint64(inLenBytes[:])
	if inLen > numHashes {
		return PoolDiff{}, fmt.Errorf("pool diff at height %d has In length %d, but only %d hashes fit",
			height, inLen, numHashes)
	}

	var outLenBytes [8]byte
	n, err = hashReader.ReadAt(outLenBytes[:], 8+int64(inLen)*chainhash.HashSize)
	if err != nil {
		return PoolDiff{}, fmt.Errorf("failed to read Out length: %w", err)
	}
	if n != 8 {
		return PoolDiff{}, fmt.Errorf("failed to read 8-bytes of Out length, got %d", n)
	}
	outLen := binary.BigEndian.Uint64(outLenBytes[:])
	if outLen != numHashes-inLen {
		return PoolDiff{}, fmt.Errorf("pool diff at height %d has Out length %d, expected %d",
			height, outLen, numHashes-inLen)
	}

	poolDiff := PoolDiff{
		In:  make([]chainhash.Hash, inLen),
		Out: make([]chainhash.Hash, outLen),
	}

	for i := range poolDiff.In {
		n, err = hashReader.Read(poolDiff.In[i][:])
		if err != nil {
			return PoolDiff{}, fmt.Errorf("failed to read In[%d] Hash: %w", i, err)
		}
		if n != chainhash.HashSize {
			return PoolDiff{}, fmt.Errorf("failed to read %d bytes of In Hash, got %d", chainhash.HashSize, n)
		}
	}

	if _, err = hashReader.Seek(8, io.SeekCurrent); err != nil { // skip over outLenBytes
		return PoolDiff{}, err
	}
	for i := range poolDiff.Out {
		n, err = hashReader.Read(poolDiff.Out[i][:])
		if err != nil {
			return PoolDiff{}, fmt.Errorf("failed to read Out[%d] Hash: %w", i, err)
		}
		if n != chainhash.HashSize {
			return PoolDiff{}, fmt.Errorf("failed to read %d bytes of Out Hash, got %d", chainhash.HashSize, n)
		}
	}

	if remaining := hashReader.Len(); remaining != 0 {
		return PoolDiff{}, fmt.Errorf("not at the end of the value; %d left", remaining)
	}
	return poolDiff, nil
}

// LoadAllPoolDiffs loads all ticket pool diffs from the bbolt DB in height
// order.
func LoadAllPoolDiffs(db *bolt.DB) ([]PoolDiff, []uint64, error) {
	var poolDiffs []PoolDiff
	var heights []uint64
	err := db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(diffsBucket)
		if b == nil {
			return errors.New("missing diffs bucket in ticket pool DB")
		}
		if n := b.Stats().KeyN; n > 0 {
			poolDiffs = make([]PoolDiff, 0, n)
			heights = make([]uint64, 0, n)
		}

		c := b.Cursor()
		var lastHeight uint64
		for k, v := c.First(); k != nil; k, v = c.Next() {
			if len(k) != 8 {
				return fmt.Errorf("invalid pool diff key length %d", len(k))
			}
			height := binary.BigEndian.Uint64(k)

			poolDiff, err := decodeDiff(height, v)
			if err != nil {
				return fmt.Errorf("key [%x / %d]. Error while fetching value [%w]",
					k, height, err)
			}

			if lastHeight+1 != height {
				return fmt.Errorf("non-contiguous pool diff height: %d after %d", height, lastHeight)
			}
			lastHeight = height
			poolDiffs = append(poolDiffs, poolDiff)
			heights = append(heights, height)
		}
		if poolDiffLen := uint64(len(poolDiffs)); poolDiffLen > 0 && poolDiffLen != lastHeight {
			return fmt.Errorf("last poolDiff Height (%d) != %d", lastHeight, poolDiffLen)
		}
		return nil
	})
	return poolDiffs, heights, err
}

// Close closes the persistent diff DB.
func (tp *TicketPool) Close() error {
	if tp.diffDB == nil {
		return nil
	}
	return tp.diffDB.Close()
}

// Tip returns the current length of the diffs slice.
func (tp *TicketPool) Tip() int64 {
	tp.mtx.RLock()
	defer tp.mtx.RUnlock()
	return tp.tip
}

// Cursor returns the current cursor, the location of the next unapplied diff.
func (tp *TicketPool) Cursor() int64 {
	tp.mtx.RLock()
	defer tp.mtx.RUnlock()
	return tp.cursor
}

// append grows the diffs slice and advances the tip height.
func (tp *TicketPool) append(diff *PoolDiff) {
	tp.tip++
	tp.diffs = append(tp.diffs, *diff)
}

// trim is the non-thread-safe version of Trim.
func (tp *TicketPool) trim() (int64, PoolDiff) {
	if tp.tip == 0 || len(tp.diffs) == 0 {
		return tp.tip, PoolDiff{}
	}
	oldTip := tp.tip
	tp.tip--
	newMaxCursor := tp.maxCursor()
	if tp.cursor > newMaxCursor {
		if err := tp.retreatTo(newMaxCursor); err != nil {
			log.Errorf("retreatTo failed: %v", err)
		}
	}
	// Trim AFTER retreating
	undo := tp.diffs[len(tp.diffs)-1]
	tp.diffs = tp.diffs[:len(tp.diffs)-1]
	if tp.diffDB != nil {
		if err := tp.diffDB.Update(func(tx *bolt.Tx) error {
			b := tx.Bucket(diffsBucket)
			if b == nil {
				return errors.New("missing diffs bucket in ticket pool DB")
			}
			return b.Delete(uint64Bytes(uint64(oldTip)))
		}); err != nil {
			log.Errorf("failed to delete trimmed pool diff at height %d: %v", oldTip, err)
		}
	}
	return tp.tip, undo
}

// Trim removes the end diff and decrements the tip height. If the cursor would
// fall beyond the end of the diffs, the removed diffs are applied in reverse.
func (tp *TicketPool) Trim() (int64, PoolDiff) {
	tp.mtx.Lock()
	defer tp.mtx.Unlock()
	return tp.trim()
}

func uint64Bytes(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// encodeDiff serializes a PoolDiff.
func encodeDiff(diff *PoolDiff) []byte {
	numIn, numOut := len(diff.In), len(diff.Out)
	dataLen := 16 + chainhash.HashSize*(numIn+numOut)

	dataBuff := bytes.NewBuffer(make([]byte, 0, dataLen))
	dataBuff.Write(uint64Bytes(uint64(numIn))) // +8
	for i := range diff.In {
		dataBuff.Write(diff.In[i][:]) // +HashSize
	}
	dataBuff.Write(uint64Bytes(uint64(numOut)))
	for i := range diff.Out {
		dataBuff.Write(diff.Out[i][:])
	}

	if dataBuff.Len() != dataLen {
		panic(fmt.Sprintf("wrong data length encoded, got %v, wanted %v", dataBuff.Len(), dataLen))
	}

	return dataBuff.Bytes()
}

// storeDiff stores the input diff for the specified height in the on-disk DB.
func storeDiff(db *bolt.DB, diff *PoolDiff, height uint64) error {
	heightBytes := uint64Bytes(height)
	diffData := encodeDiff(diff)
	return db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diffsBucket)
		if b == nil {
			return errors.New("missing diffs bucket in ticket pool DB")
		}
		b.FillPercent = 0.9
		return b.Put(heightBytes, diffData)
	})
}

func (tp *TicketPool) storeDiff(diff *PoolDiff, height int64) error {
	return storeDiff(tp.diffDB, diff, uint64(height))
}

// storeAndAppend stores the diff in the on-disk DB, and only if that succeeds
// grows the diffs slice, so that a failed write leaves the in-memory state
// unchanged. The height of the diff is used to check that it builds on the
// chain tip, and as a primary key in the DB. The caller must hold tp.mtx.
func (tp *TicketPool) storeAndAppend(diff *PoolDiff, height int64) error {
	if height != tp.tip+1 {
		return fmt.Errorf("block height %d does not build on %d", height, tp.tip)
	}
	if err := tp.storeDiff(diff, height); err != nil {
		return err
	}
	tp.append(diff)
	return nil
}

// Append stores the specified diff in the on-disk DB, and grows the diffs slice
// with it. The height of the diff is used to check that it builds on the chain
// tip, and as a primary key in the DB.
func (tp *TicketPool) Append(diff *PoolDiff, height int64) error {
	tp.mtx.Lock()
	defer tp.mtx.Unlock()
	return tp.storeAndAppend(diff, height)
}

// AppendAndAdvancePool functions like Append, except that after storing the
// diff in DB and growing the diffs slice, the ticket pool is advanced.
func (tp *TicketPool) AppendAndAdvancePool(diff *PoolDiff, height int64) error {
	tp.mtx.Lock()
	defer tp.mtx.Unlock()
	if err := tp.storeAndAppend(diff, height); err != nil {
		return err
	}
	return tp.advance()
}

// currentPool is the non-thread-safe version of CurrentPool.
func (tp *TicketPool) currentPool() ([]chainhash.Hash, int64) {
	poolSize := len(tp.pool)
	// allocate space for all the ticket hashes, but use append to avoid the
	// slice initialization having to zero initialize all of the arrays.
	pool := make([]chainhash.Hash, 0, poolSize)
	for h := range tp.pool {
		pool = append(pool, h)
	}
	return pool, tp.cursor
}

// CurrentPool gets the ticket hashes from the live ticket pool, and the current
// cursor (the height corresponding to the current pool). NOTE that the order of
// the ticket hashes is random as they are extracted from a the pool map with a
// range statement.
func (tp *TicketPool) CurrentPool() ([]chainhash.Hash, int64) {
	tp.mtx.RLock()
	defer tp.mtx.RUnlock()
	return tp.currentPool()
}

// CurrentPoolSize returns the number of tickets stored in the current pool map.
func (tp *TicketPool) CurrentPoolSize() int {
	tp.mtx.RLock()
	defer tp.mtx.RUnlock()
	return len(tp.pool)
}

// Pool attempts to get the tickets in the live pool at the specified height. It
// will advance/retreat the cursor as needed to reach the desired height, and
// then extract the tickets from the resulting pool map.
func (tp *TicketPool) Pool(height int64) ([]chainhash.Hash, error) {
	tp.mtx.Lock()
	defer tp.mtx.Unlock()

	if height < 0 {
		return nil, fmt.Errorf("invalid negative block height %d", height)
	}
	if height > tp.tip {
		return nil, fmt.Errorf("block height %d is not connected yet, tip is %d", height, tp.tip)
	}

	for height > tp.cursor {
		if err := tp.advance(); err != nil {
			return nil, err
		}
	}
	for tp.cursor > height {
		if err := tp.retreat(); err != nil {
			return nil, err
		}
	}
	p, _ := tp.currentPool()
	return p, nil
}

// advance applies the pool diff at the current cursor location, and advances
// the cursor. Note that when advancing at the last diff, the resulting cursor
// will be beyond the last element in the diffs slice.
func (tp *TicketPool) advance() error {
	if tp.cursor > tp.maxCursor() {
		return fmt.Errorf("cursor at tip, unable to advance")
	}

	diffToNext := tp.diffs[tp.cursor]
	initPoolSize := len(tp.pool)
	expectedFinalSize := initPoolSize + len(diffToNext.In) - len(diffToNext.Out)

	tp.applyDiff(diffToNext.In, diffToNext.Out)
	tp.cursor++

	if len(tp.pool) != expectedFinalSize {
		return fmt.Errorf("pool size is %d, expected %d, at height %d",
			len(tp.pool), expectedFinalSize, tp.cursor-1)
	}

	return nil
}

// advanceTo successively applies pool diffs with advance until the cursor
// reaches the desired height. Note that this function will return without error
// if the initial cursor is at or beyond the specified height.
func (tp *TicketPool) advanceTo(height int64) error {
	if height > tp.tip {
		return fmt.Errorf("cannot advance past tip")
	}
	for height > tp.cursor {
		if err := tp.advance(); err != nil {
			return err
		}
	}
	return nil
}

// AdvanceToTip advances the pool map by applying all stored diffs. Note that
// the cursor will stop just beyond the last element of the diffs slice. It will
// not be possible to advance further, only retreat.
func (tp *TicketPool) AdvanceToTip() (int64, error) {
	tp.mtx.Lock()
	defer tp.mtx.Unlock()
	err := tp.advanceTo(tp.tip)
	return tp.cursor, err
}

// retreat applies the previous diff in reverse, moving the pool map to the
// state before that diff was applied. The cursor is decremented, and may go to
// 0 but not beyond as the cursor is the location of the next unapplied diff.
func (tp *TicketPool) retreat() error {
	if tp.cursor == 0 {
		return fmt.Errorf("cursor at genesis, unable to retreat")
	}

	diffFromPrev := tp.diffs[tp.cursor-1]
	initPoolSize := len(tp.pool)
	expectedFinalSize := initPoolSize - len(diffFromPrev.In) + len(diffFromPrev.Out)

	tp.applyDiff(diffFromPrev.Out, diffFromPrev.In)
	tp.cursor--

	if len(tp.pool) != expectedFinalSize {
		return fmt.Errorf("pool size is %d, expected %d", len(tp.pool), expectedFinalSize)
	}
	return nil
}

// maxCursor returns the largest valid index into the diffs slice, or 0 when the
// slice is empty.
func (tp *TicketPool) maxCursor() int64 {
	if tp.tip == 0 {
		return 0
	}
	return tp.tip - 1
}

// retreatTo successively applies pool diffs in reverse with retreat until the
// cursor reaches the desired height. Note that this function will return
// without error if the initial cursor is at or below the specified height.
func (tp *TicketPool) retreatTo(height int64) error {
	if height < 0 || height > tp.tip {
		return fmt.Errorf("Invalid destination cursor %d", height)
	}
	for tp.cursor > height {
		if err := tp.retreat(); err != nil {
			return err
		}
	}
	return nil
}

// applyDiff adds and removes tickets from the pool map.
func (tp *TicketPool) applyDiff(in, out []chainhash.Hash) {
	initsize := len(tp.pool)
	for i := range in {
		tp.pool[in[i]] = struct{}{}
	}
	endsize := len(tp.pool)
	if endsize != initsize+len(in) {
		log.Warnf("pool grew by %d instead of %d", endsize-initsize, len(in))
	}
	initsize = endsize
	for i := range out {
		ii := len(tp.pool)
		delete(tp.pool, out[i])
		if len(tp.pool) == ii {
			log.Errorf("Failed to remove ticket %v from pool.", out[i])
		}
	}
	endsize = len(tp.pool)
	if endsize != initsize-len(out) {
		log.Warnf("pool shrank by %d instead of %d", initsize-endsize, len(out))
	}
}
