// Copyright (c) 2018-2026, The Decred developers
// See LICENSE for details.

package stakedb

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/decred/slog"
	"github.com/dgraph-io/badger"
	bolt "go.etcd.io/bbolt"
)

type badgerLogger struct {
	slog.Logger
}

type logLevel int

const (
	logLevelSquash logLevel = iota
	logLevelTrace
	logLevelDebug
	logLevelInfo
	logLevelWarn
	logLevelError
)

var logLevelOverrides = map[string]logLevel{
	"Replaying file id:":                logLevelTrace,
	"Replay took:":                      logLevelTrace,
	"Storing value log head:":           logLevelTrace,
	"Force compaction on level":         logLevelTrace,
	"Value log discard stats":           logLevelTrace,
	"Got compaction priority":           logLevelDebug,
	"Compaction for level":              logLevelDebug,
	"Running for level":                 logLevelTrace,
	"While forcing compaction on level": logLevelDebug,
}

func (l *badgerLogger) logf(defaultLevel logLevel, format string, v ...interface{}) {
	format = strings.TrimSuffix(format, "\n")
	message := fmt.Sprintf(format, v...)

	level := defaultLevel
	for substr, lvl := range logLevelOverrides {
		if strings.HasPrefix(message, substr) {
			level = lvl
			break
		}
	}

	message = "badger: " + message

	switch level {
	case logLevelSquash:
	case logLevelTrace:
		l.Logger.Tracef("%s", message)
	case logLevelDebug:
		l.Logger.Debugf("%s", message)
	case logLevelInfo:
		l.Logger.Infof("%s", message)
	case logLevelWarn:
		l.Logger.Warnf("%s", message)
	case logLevelError:
		l.Logger.Errorf("%s", message)
	default:
		l.Logger.Warnf("%s", message)
	}
}

func (l *badgerLogger) Debugf(format string, v ...interface{})   { l.logf(logLevelDebug, format, v...) }
func (l *badgerLogger) Infof(format string, v ...interface{})    { l.logf(logLevelInfo, format, v...) }
func (l *badgerLogger) Warningf(format string, v ...interface{}) { l.logf(logLevelWarn, format, v...) }
func (l *badgerLogger) Errorf(format string, v ...interface{})   { l.logf(logLevelError, format, v...) }

func badgerDBVersion(db *badger.DB) (uint32, error) {
	var ver uint32
	err := db.View(func(txn *badger.Txn) error {
		verItem, err := txn.Get(versionKey)
		if err != nil {
			if errors.Is(err, badger.ErrKeyNotFound) {
				log.Debug("Detected v0 Badger pool db with no version key.")
				return nil // ver = 0
			}
			return err
		}

		if sz := verItem.ValueSize(); sz != 4 {
			return fmt.Errorf("invalid version value size %d", sz)
		}

		return verItem.Value(func(v []byte) error {
			ver = binary.BigEndian.Uint32(v)
			return nil
		})
	})
	return ver, err
}

func loadBadgerPoolDiffsV0(db *badger.DB) ([]PoolDiff, []uint64, error) {
	var poolDiffs []PoolDiff
	var heights []uint64
	err := db.View(func(txn *badger.Txn) error {
		opts := badger.IteratorOptions{
			PrefetchValues: true,
			PrefetchSize:   1000,
			Reverse:        false,
			AllVersions:    false,
		}
		it := txn.NewIterator(opts)
		defer it.Close()

		var lastHeight uint64
		for it.Rewind(); it.Valid(); it.Next() {
			item := it.Item()
			if len(item.Key()) != 8 {
				return fmt.Errorf("invalid v0 Badger key length %d", len(item.Key()))
			}
			height := binary.BigEndian.Uint64(item.Key())

			var poolDiff PoolDiff
			errTx := item.Value(func(v []byte) error {
				if err := gob.NewDecoder(bytes.NewReader(v)).Decode(&poolDiff); err != nil {
					log.Errorf("failed to decode PoolDiff[%d]: %v", height, err)
					return err
				}
				return nil
			})
			if errTx != nil {
				return fmt.Errorf("key [%x / %d]. Error while fetching value [%v]",
					item.Key(), height, errTx)
			}

			if lastHeight+1 != height {
				return fmt.Errorf("non-contiguous pool diff height: got %d after %d", height, lastHeight)
			}
			lastHeight = height
			poolDiffs = append(poolDiffs, poolDiff)
			heights = append(heights, height)
		}
		if poolDiffLen := uint64(len(poolDiffs)); poolDiffLen > 0 && poolDiffLen != lastHeight {
			return fmt.Errorf("last poolDiff height (%d) != count (%d)", lastHeight, poolDiffLen)
		}
		return nil
	})
	return poolDiffs, heights, err
}

func loadBadgerPoolDiffsV1(db *badger.DB) ([]PoolDiff, []uint64, error) {
	var poolDiffs []PoolDiff
	var heights []uint64
	err := db.View(func(txn *badger.Txn) error {
		opts := badger.IteratorOptions{
			PrefetchValues: true,
			PrefetchSize:   1000,
			Reverse:        false,
			AllVersions:    false,
		}
		it := txn.NewIterator(opts)
		defer it.Close()

		var lastHeight uint64
		for it.Rewind(); it.Valid(); it.Next() {
			item := it.Item()
			if item.UserMeta() == 1 {
				continue
			}
			key := item.Key()
			if len(key) != 8 {
				return fmt.Errorf("invalid v1 Badger key length %d", len(key))
			}
			height := binary.BigEndian.Uint64(key)

			var poolDiff PoolDiff
			errTx := item.Value(func(v []byte) error {
				var err error
				poolDiff, err = decodeDiff(height, v)
				return err
			})
			if errTx != nil {
				return fmt.Errorf("key [%x / %d]. Error while fetching value [%v]",
					key, height, errTx)
			}

			if lastHeight+1 != height {
				return fmt.Errorf("non-contiguous pool diff height: got %d after %d", height, lastHeight)
			}
			lastHeight = height
			poolDiffs = append(poolDiffs, poolDiff)
			heights = append(heights, height)
		}
		if poolDiffLen := uint64(len(poolDiffs)); poolDiffLen > 0 && poolDiffLen != lastHeight {
			return fmt.Errorf("last poolDiff height (%d) != count (%d)", lastHeight, poolDiffLen)
		}
		return nil
	})
	return poolDiffs, heights, err
}

func loadBadgerPoolDiffs(badgerDir string) ([]PoolDiff, []uint64, error) {
	opts := badger.DefaultOptions(badgerDir)
	opts.Logger = &badgerLogger{log}
	db, err := badger.Open(opts)
	if err == badger.ErrTruncateNeeded {
		log.Warnf("Legacy Badger ticket pool db needs truncation: %v", err)
		opts.Truncate = true
		db, err = badger.Open(opts)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed badger.Open(%s): %w", badgerDir, err)
	}
	defer db.Close()

	ver, err := badgerDBVersion(db)
	if err != nil {
		return nil, nil, err
	}
	switch ver {
	case 0:
		return loadBadgerPoolDiffsV0(db)
	case 1:
		return loadBadgerPoolDiffsV1(db)
	default:
		return nil, nil, fmt.Errorf("unsupported legacy Badger pool DB version %d", ver)
	}
}

// migrateBadgerToBolt reads all pool diffs from a legacy Badger v1 directory
// and writes them atomically into a new bbolt file at boltPath.
func migrateBadgerToBolt(badgerDir, boltPath string) (int, error) {
	diffs, heights, err := loadBadgerPoolDiffs(badgerDir)
	if err != nil {
		return 0, fmt.Errorf("reading legacy Badger DB %s: %w", badgerDir, err)
	}

	tmpPath := boltPath + ".tmp"
	if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("removing stale migration temp file %s: %w", tmpPath, err)
	}

	db, err := bolt.Open(tmpPath, 0600, &bolt.Options{
		Timeout:        5 * time.Second,
		NoSync:         true,
		NoFreelistSync: true,
	})
	if err != nil {
		return 0, fmt.Errorf("opening migration target %s: %w", tmpPath, err)
	}

	ok := false
	defer func() {
		if !ok {
			_ = db.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := initBoltBuckets(db); err != nil {
		return 0, err
	}

	const batchSize = 50000
	for start := 0; start < len(diffs); start += batchSize {
		end := start + batchSize
		if end > len(diffs) {
			end = len(diffs)
		}
		err := db.Update(func(tx *bolt.Tx) error {
			b := tx.Bucket(diffsBucket)
			b.FillPercent = 0.9
			for i := start; i < end; i++ {
				if err := b.Put(uint64Bytes(heights[i]), encodeDiff(&diffs[i])); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return 0, fmt.Errorf("writing migrated pool diffs [%d:%d]: %w", start, end, err)
		}
	}

	if err := db.Sync(); err != nil {
		return 0, fmt.Errorf("syncing migrated bbolt DB: %w", err)
	}
	if err := db.Close(); err != nil {
		return 0, fmt.Errorf("closing migrated bbolt DB: %w", err)
	}

	if err := os.Rename(tmpPath, boltPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("renaming %s to %s: %w", tmpPath, boltPath, err)
	}
	ok = true
	return len(diffs), nil
}
