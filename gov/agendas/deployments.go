// Copyright (c) 2018-2021, The Decred developers
// See LICENSE for details.

// Package agendas manages the various deployment agendas that are directly
// voted upon with the vote bits in vote transactions.
package agendas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/decred/dcrd/dcrjson/v4"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrdata/v8/db/dbtypes"
	"github.com/decred/dcrdata/v8/semver"
	bolt "go.etcd.io/bbolt"
)

// ErrNotFound is returned when an agenda is not present in the database.
var ErrNotFound = errors.New("not found")

// AgendaDB represents the data for the stored DB.
type AgendaDB struct {
	sdb           *bolt.DB
	stakeVersions []uint32
	deploySource  DeploymentSource
}

// AgendaTagged has the same fields as chainjson.Agenda plus the VoteVersion
// field.
type AgendaTagged struct {
	ID             string                   `json:"id"`
	Description    string                   `json:"description"`
	Mask           uint16                   `json:"mask"`
	StartTime      uint64                   `json:"starttime"`
	ExpireTime     uint64                   `json:"expiretime"`
	Status         dbtypes.AgendaStatusType `json:"status"`
	QuorumProgress float64                  `json:"quorumprogress"`
	Choices        []chainjson.Choice       `json:"choices"`
	VoteVersion    uint32                   `json:"voteversion"`
}

var (
	// dbVersion is the current required version of the agendas.db.
	dbVersion = semver.NewSemver(2, 0, 0)

	metaBucket    = []byte("meta")
	agendasBucket = []byte("agendas")
	versionKey    = []byte("version")
)

// DeploymentSource provides a cleaner way to track the rpcclient methods used
// in this package. It also allows usage of alternative implementations to
// satisfy the interface.
type DeploymentSource interface {
	GetVoteInfo(ctx context.Context, version uint32) (*chainjson.GetVoteInfoResult, error)
}

func initAgendasBolt(db *bolt.DB) error {
	var version string
	err := db.View(func(tx *bolt.Tx) error {
		if mb := tx.Bucket(metaBucket); mb != nil {
			if v := mb.Get(versionKey); v != nil {
				version = string(v)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	if version == dbVersion.String() {
		return db.Update(func(tx *bolt.Tx) error {
			if _, err := tx.CreateBucketIfNotExists(agendasBucket); err != nil {
				return err
			}
			return nil
		})
	}

	// Schema mismatch (including legacy StormDB format): wipe all buckets and
	// initialize fresh bbolt buckets.
	err = db.Update(func(tx *bolt.Tx) error {
		var existing [][]byte
		if err := tx.ForEach(func(name []byte, _ *bolt.Bucket) error {
			cp := make([]byte, len(name))
			copy(cp, name)
			existing = append(existing, cp)
			return nil
		}); err != nil {
			return err
		}
		for _, name := range existing {
			if err := tx.DeleteBucket(name); err != nil {
				return err
			}
		}

		mb, err := tx.CreateBucket(metaBucket)
		if err != nil {
			return err
		}
		if err := mb.Put(versionKey, []byte(dbVersion.String())); err != nil {
			return err
		}
		_, err = tx.CreateBucket(agendasBucket)
		return err
	})
	if err != nil {
		return err
	}
	log.Infof("agendas.db version %v was set", dbVersion)
	return nil
}

// NewAgendasDB opens an existing database or creates a new one using the
// specified file name. It checks the DB version, recreates buckets on schema
// change, and discovers stake versions from the deployment source.
func NewAgendasDB(client DeploymentSource, dbPath string) (*AgendaDB, error) {
	if dbPath == "" {
		return nil, fmt.Errorf("empty db Path found")
	}

	if client == DeploymentSource(nil) {
		return nil, fmt.Errorf("invalid deployment source found")
	}

	_, err := os.Stat(dbPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	db, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, err
	}
	var ok bool
	defer func() {
		if !ok {
			_ = db.Close()
		}
	}()

	if err = initAgendasBolt(db); err != nil {
		return nil, err
	}

	// Determine stake versions known by dcrd.
	stakeVersions, err := listStakeVersions(client)
	if err != nil {
		return nil, err
	}

	adb := &AgendaDB{
		sdb:           db,
		deploySource:  client,
		stakeVersions: stakeVersions,
	}
	ok = true
	return adb, nil
}

func listStakeVersions(client DeploymentSource) ([]uint32, error) {
	agendaIDs := func(agendas []chainjson.Agenda) (ids []string) {
		for i := range agendas {
			ids = append(ids, agendas[i].ID)
		}
		return
	}

	var firstVer uint32
	for {
		voteInfo, err := client.GetVoteInfo(context.TODO(), firstVer)
		if err == nil {
			// That's the first version.
			log.Debugf("Stake version %d: %v", firstVer, agendaIDs(voteInfo.Agendas))
			// startTime = voteInfo.Agendas[0].StartTime
			break
		}

		if jerr, ok := err.(*dcrjson.RPCError); ok &&
			jerr.Code == dcrjson.ErrRPCInvalidParameter {
			firstVer++
			if firstVer == 10 {
				log.Warnf("No stake versions found < 10. aborting scan")
				return nil, nil
			}
			continue
		}

		return nil, err
	}

	versions := []uint32{firstVer}
	for i := firstVer + 1; ; i++ {
		voteInfo, err := client.GetVoteInfo(context.TODO(), i)
		if err == nil {
			log.Debugf("Stake version %d: %v", i, agendaIDs(voteInfo.Agendas))
			versions = append(versions, i)
			continue
		}

		if jerr, ok := err.(*dcrjson.RPCError); ok &&
			jerr.Code == dcrjson.ErrRPCInvalidParameter {
			break
		}

		// Something went wrong.
		return nil, err
	}

	return versions, nil
}

// Close should be called when you are done with the AgendaDB to close the
// underlying database.
func (db *AgendaDB) Close() error {
	if db == nil || db.sdb == nil {
		return nil
	}
	return db.sdb.Close()
}

// loadAgenda retrieves an agenda corresponding to the specified unique agenda
// ID, or returns ErrNotFound if it does not exist.
func (db *AgendaDB) loadAgenda(agendaID string) (*AgendaTagged, error) {
	var agenda *AgendaTagged
	err := db.sdb.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(agendasBucket)
		if b == nil {
			return ErrNotFound
		}
		raw := b.Get([]byte(agendaID))
		if raw == nil {
			return ErrNotFound
		}
		var a AgendaTagged
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		agenda = &a
		return nil
	})
	return agenda, err
}

// agendasForVoteVersion fetches the agendas using the vote versions provided.
func agendasForVoteVersion(ver uint32, client DeploymentSource) ([]AgendaTagged, error) {
	voteInfo, err := client.GetVoteInfo(context.TODO(), ver)
	if err != nil {
		return nil, err
	}

	// Set the agendas slice capacity.
	agendas := make([]AgendaTagged, 0, len(voteInfo.Agendas))
	for i := range voteInfo.Agendas {
		v := &voteInfo.Agendas[i]
		agendas = append(agendas, AgendaTagged{
			ID:             v.ID,
			Description:    v.Description,
			Mask:           v.Mask,
			StartTime:      v.StartTime,
			ExpireTime:     v.ExpireTime,
			Status:         dbtypes.AgendaStatusFromStr(v.Status),
			QuorumProgress: v.QuorumProgress,
			Choices:        v.Choices,
			VoteVersion:    voteInfo.VoteVersion,
		})
	}

	return agendas, nil
}

// updateDB updates the agenda data for all configured vote versions.
// chainjson.GetVoteInfoResult and chaincfg.ConsensusDeployment hold almost
// similar data contents but chaincfg.Vote does not contain the important vote
// status field that is found in chainjson.Agenda.
func (db *AgendaDB) updateDB() (int, error) {
	agendas := make([]AgendaTagged, 0, len(db.stakeVersions))
	for _, voteVersion := range db.stakeVersions {
		taggedAgendas, err := agendasForVoteVersion(voteVersion, db.deploySource)
		if err != nil || len(taggedAgendas) == 0 {
			return -1, fmt.Errorf("vote version %d agendas retrieval failed: %v",
				voteVersion, err)
		}

		agendas = append(agendas, taggedAgendas...)
	}

	err := db.sdb.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(agendasBucket)
		if err != nil {
			return err
		}
		for i := range agendas {
			agenda := &agendas[i]
			raw, err := json.Marshal(agenda)
			if err != nil {
				return fmt.Errorf("agenda '%s' marshal failed: %w", agenda.Description, err)
			}
			if err := b.Put([]byte(agenda.ID), raw); err != nil {
				return fmt.Errorf("agenda '%s' was not saved: %w", agenda.Description, err)
			}
		}
		return nil
	})
	if err != nil {
		return -1, err
	}

	return len(agendas), nil
}

// storeAgenda saves an agenda in the database.
func (db *AgendaDB) storeAgenda(agenda *AgendaTagged) error {
	raw, err := json.Marshal(agenda)
	if err != nil {
		return err
	}
	return db.sdb.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(agendasBucket)
		if err != nil {
			return err
		}
		return b.Put([]byte(agenda.ID), raw)
	})
}

// UpdateAgendas updates agenda data for all configured vote versions.
func (db *AgendaDB) UpdateAgendas() error {
	if db.stakeVersions == nil {
		log.Debugf("skipping agendas update")
		return nil
	}

	numRecords, err := db.updateDB()
	if err != nil {
		return fmt.Errorf("agendas.UpdateAgendas failed: %v", err)
	}

	log.Infof("%d agenda records (agendas) were updated", numRecords)
	return nil
}

// AgendaInfo fetches an agenda's details given its agendaID.
func (db *AgendaDB) AgendaInfo(agendaID string) (*AgendaTagged, error) {
	if db.stakeVersions == nil {
		return nil, fmt.Errorf("No deployments")
	}

	agenda, err := db.loadAgenda(agendaID)
	if err != nil {
		return nil, err
	}

	return agenda, nil
}

// AllAgendas returns all agendas and their info in the db ordered by
// VoteVersion descending, then ID descending.
func (db *AgendaDB) AllAgendas() (agendas []*AgendaTagged, err error) {
	if db.stakeVersions == nil {
		return []*AgendaTagged{}, nil
	}

	err = db.sdb.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(agendasBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var a AgendaTagged
			if err := json.Unmarshal(v, &a); err != nil {
				return err
			}
			agendas = append(agendas, &a)
			return nil
		})
	})
	if err != nil {
		log.Errorf("Failed to fetch data from Agendas DB: %v", err)
		return nil, err
	}

	sort.Slice(agendas, func(i, j int) bool {
		if agendas[i].VoteVersion != agendas[j].VoteVersion {
			return agendas[i].VoteVersion > agendas[j].VoteVersion
		}
		return agendas[i].ID > agendas[j].ID
	})
	return agendas, nil
}
