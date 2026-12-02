// Copyright (c) 2019-2021, The Decred developers
// See LICENSE for details.

package politeia

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	pitypes "github.com/decred/dcrdata/gov/v6/politeia/types"
	"github.com/decred/dcrdata/v8/semver"
	commentsv1 "github.com/decred/politeia/politeiawww/api/comments/v1"
	recordsv1 "github.com/decred/politeia/politeiawww/api/records/v1"
	ticketvotev1 "github.com/decred/politeia/politeiawww/api/ticketvote/v1"
	piclient "github.com/decred/politeia/politeiawww/client"
	bolt "go.etcd.io/bbolt"
)

// ErrNotFound is returned when a proposal token is not found in the database.
var ErrNotFound = errors.New("not found")

var (
	// errDef defines the default error returned if the proposals db was not
	// initialized correctly.
	errDef = fmt.Errorf("ProposalDB was not initialized correctly")

	// dbVersion is the current required version of the proposals.db.
	dbVersion = semver.NewSemver(3, 0, 0)

	metaBucket      = []byte("meta")
	proposalsBucket = []byte("proposals")
	chartsBucket    = []byte("charts")
	versionKey      = []byte("version")
)

// ProposalsDB defines the object that interacts with the local proposals
// db, and with decred's politeia server.
type ProposalsDB struct {
	lastSync int64  // atomic
	updating uint32 // atomic
	dbP      *bolt.DB
	client   *piclient.Client
	APIPath  string
}

func initProposalsBolt(db *bolt.DB) error {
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
			if _, err := tx.CreateBucketIfNotExists(proposalsBucket); err != nil {
				return err
			}
			_, err := tx.CreateBucketIfNotExists(chartsBucket)
			return err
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
		if _, err := tx.CreateBucket(proposalsBucket); err != nil {
			return err
		}
		_, err = tx.CreateBucket(chartsBucket)
		return err
	})
	if err != nil {
		return err
	}
	log.Infof("proposals.db version %v was set", dbVersion)
	return nil
}

// NewProposalsDB opens an existing database or creates a new bbolt DB
// instance with the provided path. It also sets up a new politeia http
// client and returns them on a proposals DB instance.
func NewProposalsDB(politeiaURL, dbPath string) (*ProposalsDB, error) {
	// Validate arguments
	if politeiaURL == "" {
		return nil, errors.New("missing Politeia URL")
	}
	if dbPath == "" {
		return nil, errors.New("missing db path")
	}

	// Check path and open bbolt DB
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

	if err = initProposalsBolt(db); err != nil {
		return nil, err
	}

	u, err := url.Parse(politeiaURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid Politeia URL %q", politeiaURL)
	}

	pc, err := piclient.New(politeiaURL+"/api", piclient.Opts{})
	if err != nil {
		return nil, err
	}

	proposalDB := &ProposalsDB{
		dbP:     db,
		client:  pc,
		APIPath: politeiaURL,
	}
	ok = true
	return proposalDB, nil
}

// Close closes the proposal DB instance.
func (db *ProposalsDB) Close() error {
	if db == nil || db.dbP == nil {
		return nil
	}

	return db.dbP.Close()
}

// ProposalsLastSync reads the last sync timestamp from the atomic db.
//
// Satisfies the PoliteiaBackend interface.
func (db *ProposalsDB) ProposalsLastSync() int64 {
	return atomic.LoadInt64(&db.lastSync)
}

// ProposalsSync is responsible for keeping an up-to-date database synced
// with politeia's latest updates.
//
// Satisfies the PoliteiaBackend interface.
func (db *ProposalsDB) ProposalsSync() error {
	// Sanity check
	if db == nil || db.dbP == nil {
		return errDef
	}

	if !atomic.CompareAndSwapUint32(&db.updating, 0, 1) {
		log.Debug("ProposalsSync: proposals update already in progress.")
		return nil
	}
	defer atomic.StoreUint32(&db.updating, 0)

	// Save the timestamp of the last update check.
	defer atomic.StoreInt64(&db.lastSync, time.Now().UTC().Unix())

	// Update db with any new proposals on politeia server.
	err := db.proposalsNewUpdate()
	if err != nil {
		return err
	}

	// Update all current proposals who might still be suffering changes
	// with edits, and that has undergone some data change.
	err = db.proposalsInProgressUpdate()
	if err != nil {
		return err
	}

	// Update vote results data on finished proposals that are not yet
	// fully synced with politeia.
	err = db.proposalsVoteResultsUpdate()
	if err != nil {
		return err
	}

	log.Info("Politeia records were synced.")

	return nil
}

// ProposalsAll fetches the proposals data from the local db (without loading
// vote chart payloads). The argument filterByVoteStatus is optional.
//
// Satisfies the PoliteiaBackend interface.
func (db *ProposalsDB) ProposalsAll(offset, rowsCount int,
	filterByVoteStatus ...int) ([]*pitypes.ProposalRecord, int, error) {
	// Sanity check
	if db == nil || db.dbP == nil {
		return nil, 0, errDef
	}

	filterActive := len(filterByVoteStatus) > 0
	var filterStatus ticketvotev1.VoteStatusT
	if filterActive {
		filterStatus = ticketvotev1.VoteStatusT(filterByVoteStatus[0])
	}

	var matched []*pitypes.ProposalRecord
	err := db.dbP.View(func(tx *bolt.Tx) error {
		pb := tx.Bucket(proposalsBucket)
		if pb == nil {
			return nil
		}
		return pb.ForEach(func(_, v []byte) error {
			var p pitypes.ProposalRecord
			if err := json.Unmarshal(v, &p); err != nil {
				return err
			}
			if filterActive && p.VoteStatus != filterStatus {
				return nil
			}
			matched = append(matched, &p)
			return nil
		})
	})
	if err != nil {
		return nil, 0, err
	}

	totalCount := len(matched)

	// Return the proposals listing starting with the newest.
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Timestamp != matched[j].Timestamp {
			return matched[i].Timestamp > matched[j].Timestamp
		}
		return matched[i].Token > matched[j].Token
	})

	if offset < 0 {
		offset = 0
	}
	if offset >= totalCount || rowsCount <= 0 {
		return nil, totalCount, nil
	}
	end := offset + rowsCount
	if end > totalCount {
		end = totalCount
	}

	return matched[offset:end], totalCount, nil
}

// ProposalByToken retrieves the proposal (including its vote chart data, if
// stored) for the given token argument.
//
// Satisfies the PoliteiaBackend interface.
func (db *ProposalsDB) ProposalByToken(token string) (*pitypes.ProposalRecord, error) {
	if db == nil || db.dbP == nil {
		return nil, errDef
	}

	var proposal *pitypes.ProposalRecord
	err := db.dbP.View(func(tx *bolt.Tx) error {
		pb := tx.Bucket(proposalsBucket)
		if pb == nil {
			return ErrNotFound
		}
		raw := pb.Get([]byte(token))
		if raw == nil {
			return ErrNotFound
		}
		var p pitypes.ProposalRecord
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if cb := tx.Bucket(chartsBucket); cb != nil {
			if chartRaw := cb.Get([]byte(token)); chartRaw != nil {
				var cd pitypes.ProposalChartData
				if err := json.Unmarshal(chartRaw, &cd); err != nil {
					return err
				}
				p.ChartData = &cd
			}
		}
		proposal = &p
		return nil
	})
	return proposal, err
}

// fetchProposalsData returns the parsed vetted proposals from politeia
// API's. It cooks up the data needed to save the proposals in stormdb. It
// first fetches the proposal details, then comments and then vote summary.
// This data is needed for the information provided in the dcrdata UI. The
// data returned does not include ticket vote data.
func (db *ProposalsDB) fetchProposalsData(tokens []string) ([]*pitypes.ProposalRecord, error) {
	// Fetch record details for each token from the inventory.
	recordDetails, err := db.fetchRecordDetails(tokens)
	if err != nil {
		return nil, err
	}

	// Fetch comments count for each token from the inventory.
	commentsCounts, err := db.fetchCommentsCounts(tokens)
	if err != nil {
		return nil, err
	}

	// Fetch vote summary for each token from the inventory.
	voteSummaries, err := db.fetchTicketVoteSummaries(tokens)
	if err != nil {
		return nil, err
	}

	// Iterate through every record and feed data used by dcrdata
	proposals := make([]*pitypes.ProposalRecord, 0, len(recordDetails))
	for _, record := range recordDetails {
		// Record data
		proposal := &pitypes.ProposalRecord{
			State:     record.State,
			Status:    record.Status,
			Version:   record.Version,
			Timestamp: uint64(record.Timestamp),
			Username:  record.Username,
			Token:     record.CensorshipRecord.Token,
		}

		// Proposal metadata
		pm, err := proposalMetadataDecode(record.Files)
		if err != nil {
			return nil, fmt.Errorf("proposalMetadataDecode err: %w", err)
		}
		proposal.Name = pm.Name

		// User metadata
		um, err := userMetadataDecode(record.Metadata)
		if err != nil {
			return nil, fmt.Errorf("userMetadataDecode err: %w", err)
		}
		proposal.UserID = um.UserID

		// Comments count
		commentsCount, ok := commentsCounts[proposal.Token]
		if !ok {
			log.Errorf("Comments count for proposal %v not returned by API", proposal.Token)
			continue
		}
		proposal.CommentsCount = int32(commentsCount)

		// Vote summary data
		summary, ok := voteSummaries[proposal.Token]
		if !ok {
			log.Errorf("Vote summary for proposal %v not returned by API", proposal.Token)
			continue
		}
		proposal.VoteStatus = summary.Status
		proposal.VoteResults = summary.Results
		proposal.EligibleTickets = summary.EligibleTickets
		proposal.StartBlockHeight = summary.StartBlockHeight
		proposal.EndBlockHeight = summary.EndBlockHeight
		proposal.QuorumPercentage = summary.QuorumPercentage
		proposal.PassPercentage = summary.PassPercentage

		var totalVotes uint64
		for _, v := range summary.Results {
			totalVotes += v.Votes
		}
		proposal.TotalVotes = totalVotes

		// Status change metadata
		statusTimestamps, changeMsg, err := statusChangeMetadataDecode(record.Metadata)
		if err != nil {
			return nil, fmt.Errorf("statusChangeMetadataDecode err: %w", err)
		}
		proposal.PublishedAt = uint64(statusTimestamps.published)
		proposal.CensoredAt = uint64(statusTimestamps.censored)
		proposal.AbandonedAt = uint64(statusTimestamps.abandoned)
		proposal.StatusChangeMsg = changeMsg

		// Append proposal after inserting the relevant data
		proposals = append(proposals, proposal)
	}

	return proposals, nil
}

const (
	maxVettedInventoryPages  = 1000
	maxVettedInventoryTokens = 100000
)

// fetchVettedTokens fetches all vetted tokens ordered by the timestamp of
// their last status change.
func (db *ProposalsDB) fetchVettedTokensInventory() ([]string, error) {
	page := uint32(1)
	var vettedTokens []string
	var prevFirstToken string
	for {
		if page > maxVettedInventoryPages {
			return nil, fmt.Errorf("pi client RecordInventoryOrdered exceeded maximum page limit (%d)", maxVettedInventoryPages)
		}
		inventoryReq := recordsv1.InventoryOrdered{
			State: recordsv1.RecordStateVetted,
			Page:  page,
		}
		reply, err := db.client.RecordInventoryOrdered(inventoryReq)
		if err != nil {
			return nil, fmt.Errorf("pi client RecordInventoryOrdered err: %w", err)
		}

		// A server that ignores the page number would otherwise return the
		// same full page forever.
		if len(reply.Tokens) > 0 && reply.Tokens[0] == prevFirstToken {
			return nil, fmt.Errorf("pi client RecordInventoryOrdered returned the same tokens for pages %d and %d", page-1, page)
		}
		if len(reply.Tokens) > 0 {
			prevFirstToken = reply.Tokens[0]
		}

		if len(vettedTokens)+len(reply.Tokens) > maxVettedInventoryTokens {
			return nil, fmt.Errorf("pi client RecordInventoryOrdered exceeded maximum token limit (%d)", maxVettedInventoryTokens)
		}
		vettedTokens = append(vettedTokens, reply.Tokens...)

		if len(reply.Tokens) < int(recordsv1.InventoryPageSize) {
			// Break loop if we fetch last page. An empty token slice is
			// returned if we request an non-existent/empty page, so in the
			// case of the last page size being equal to the limit page size,
			// we'll fetch an empty page afterwords and know the last page was
			// fetched.
			break
		}

		page++
	}

	return vettedTokens, nil
}

// fetchRecordDetails fetches the record details of the given proposal tokens.
func (db *ProposalsDB) fetchRecordDetails(tokens []string) (map[string]*recordsv1.Record, error) {
	records := make(map[string]*recordsv1.Record, len(tokens))
	for _, token := range tokens {
		detailsReq := recordsv1.Details{
			Token: token,
		}
		dr, err := db.client.RecordDetails(detailsReq)
		if err != nil {
			return nil, fmt.Errorf("pi client RecordDetails err: %w", err)
		}
		records[token] = dr
	}

	return records, nil
}

// fetchCommentsCounts fetches the comments counts for the given proposal tokens.
func (db *ProposalsDB) fetchCommentsCounts(tokens []string) (map[string]uint32, error) {
	commentsCounts := make(map[string]uint32, len(tokens))
	paginatedTokens := paginateTokens(tokens, commentsv1.CountPageSize)
	for i := range paginatedTokens {
		cr, err := db.client.CommentCount(commentsv1.Count{
			Tokens: paginatedTokens[i],
		})
		if err != nil {
			return nil, fmt.Errorf("pi client CommentCount err: %w", err)
		}
		for token, count := range cr.Counts {
			commentsCounts[token] = count
		}
	}
	return commentsCounts, nil
}

// fetchTicketVoteSummaries fetches the vote summaries for the given proposal tokens.
func (db *ProposalsDB) fetchTicketVoteSummaries(tokens []string) (map[string]ticketvotev1.Summary, error) {
	voteSummaries := make(map[string]ticketvotev1.Summary, len(tokens))
	paginatedTokens := paginateTokens(tokens, ticketvotev1.SummariesPageSize)
	for i := range paginatedTokens {
		sr, err := db.client.TicketVoteSummaries(ticketvotev1.Summaries{
			Tokens: paginatedTokens[i],
		})
		if err != nil {
			return nil, fmt.Errorf("pi client TicketVoteSummaries err: %w", err)
		}
		for token := range sr.Summaries {
			voteSummaries[token] = sr.Summaries[token]
		}
	}
	return voteSummaries, nil
}

// paginateTokens paginates tokens in a matrix according to the provided
// page size.
func paginateTokens(tokens []string, pageSize uint32) [][]string {
	n := len(tokens) / int(pageSize) // number of pages needed
	if len(tokens)%int(pageSize) != 0 {
		n++
	}
	ts := make([][]string, n)
	page := 0
	for i := 0; i < len(tokens); i++ {
		if len(ts[page]) >= int(pageSize) {
			page++
		}
		ts[page] = append(ts[page], tokens[i])
	}
	return ts
}

// fetchTicketVoteResults fetches the vote data for the given proposal token,
// then builds and returns its parsed chart data.
func (db *ProposalsDB) fetchTicketVoteResults(token string) (*pitypes.ProposalChartData, error) {
	// Fetch ticket votes details to acquire vote bits options info.
	details, err := db.client.TicketVoteDetails(ticketvotev1.Details{
		Token: token,
	})
	if err != nil {
		return nil, fmt.Errorf("pi client TicketVoteDetails err: %w", err)
	}
	if details == nil || details.Vote == nil {
		return nil, fmt.Errorf("pi client TicketVoteDetails returned nil vote details for %s", token)
	}

	// Maps the vote bits option to their respective string ID.
	voteOptsMap := make(map[uint64]string)
	for _, opt := range details.Vote.Params.Options {
		voteOptsMap[opt.Bit] = opt.ID
	}

	tvr, err := db.client.TicketVoteResults(ticketvotev1.Results{
		Token: token,
	})
	if err != nil {
		return nil, fmt.Errorf("pi client TicketVoteResults err: %w", err)
	}
	if tvr == nil {
		return nil, fmt.Errorf("pi client TicketVoteResults returned nil reply for %s", token)
	}

	// Parse proposal chart data from the ticket vote results reply and
	// sort it afterwords.
	type voteData struct {
		yes, no   uint64
		timestamp int64
	}
	votes := make([]*voteData, 0, len(tvr.Votes))
	for iv := range tvr.Votes {
		// Vote bit comes as a hexadecimal number in the format of a string.
		// Convert it to uint64.
		bit, err := strconv.ParseUint(tvr.Votes[iv].VoteBit, 16, 64)
		if err != nil {
			return nil, err
		}

		// Verify vote bit is valid.
		err = voteBitVerify(details.Vote.Params.Options,
			details.Vote.Params.Mask, bit)
		if err != nil {
			return nil, err
		}

		// Parse relevant data.
		var vd voteData
		switch voteOptsMap[bit] {
		case ticketvotev1.VoteOptionIDApprove:
			vd.yes = 1
			vd.no = 0
		case ticketvotev1.VoteOptionIDReject:
			vd.no = 1
			vd.yes = 0
		default:
			log.Warnf("Unknown vote option ID %v", voteOptsMap[bit])
			continue
		}
		vd.timestamp = tvr.Votes[iv].Timestamp
		votes = append(votes, &vd)
	}
	sort.Slice(votes, func(i, j int) bool {
		return votes[i].timestamp < votes[j].timestamp
	})

	// Build data for the returned proposal chart data object.
	var (
		yes   = make([]uint64, 0, len(votes))
		no    = make([]uint64, 0, len(votes))
		times = make([]int64, 0, len(votes))
	)
	for _, vote := range votes {
		yes = append(yes, vote.yes)
		no = append(no, vote.no)
		times = append(times, vote.timestamp)
	}

	return &pitypes.ProposalChartData{
		Yes:  yes,
		No:   no,
		Time: times,
	}, nil
}

func putProposalTx(tx *bolt.Tx, proposal *pitypes.ProposalRecord) error {
	pb, err := tx.CreateBucketIfNotExists(proposalsBucket)
	if err != nil {
		return err
	}
	cb, err := tx.CreateBucketIfNotExists(chartsBucket)
	if err != nil {
		return err
	}

	key := []byte(proposal.Token)
	if proposal.ID == 0 {
		if existingRaw := pb.Get(key); existingRaw != nil {
			var existing pitypes.ProposalRecord
			if err := json.Unmarshal(existingRaw, &existing); err == nil && existing.ID != 0 {
				proposal.ID = existing.ID
			}
		}
		if proposal.ID == 0 {
			seq, err := pb.NextSequence()
			if err != nil {
				return err
			}
			proposal.ID = int(seq)
		}
	}

	// Store proposal metadata without ChartData so listing queries stay small.
	metaCopy := *proposal
	metaCopy.ChartData = nil
	metaRaw, err := json.Marshal(&metaCopy)
	if err != nil {
		return fmt.Errorf("marshal proposal %s: %w", proposal.Token, err)
	}
	if err := pb.Put(key, metaRaw); err != nil {
		return err
	}

	if proposal.ChartData != nil {
		chartRaw, err := json.Marshal(proposal.ChartData)
		if err != nil {
			return fmt.Errorf("marshal chart data %s: %w", proposal.Token, err)
		}
		if err := cb.Put(key, chartRaw); err != nil {
			return err
		}
	}
	return nil
}

func (db *ProposalsDB) updateProposal(proposal *pitypes.ProposalRecord) error {
	return db.dbP.Update(func(tx *bolt.Tx) error {
		return putProposalTx(tx, proposal)
	})
}

// proposalsSave saves the batch proposals data to the db. This is ran when the
// proposals sync function finds new proposals that don't exist on our db yet.
// Before saving a proposal to the db, set the synced property to false to
// indicate that the proposal is not fully synced with politeia yet.
func (db *ProposalsDB) proposalsSave(proposals []*pitypes.ProposalRecord) error {
	return db.dbP.Update(func(tx *bolt.Tx) error {
		for _, proposal := range proposals {
			proposal.Synced = false
			if err := putProposalTx(tx, proposal); err != nil {
				return fmt.Errorf("bbolt save err: %w", err)
			}
		}
		return nil
	})
}

// proposalsNewUpdate verifies if there are any new proposals on the politeia
// server that are not yet synced with our local DB.
func (db *ProposalsDB) proposalsNewUpdate() error {
	log.Infof("Loading all proposal tokens from DB...")
	proposalsMap := make(map[string]struct{})
	err := db.dbP.View(func(tx *bolt.Tx) error {
		pb := tx.Bucket(proposalsBucket)
		if pb == nil {
			return nil
		}
		return pb.ForEach(func(k, _ []byte) error {
			proposalsMap[string(k)] = struct{}{}
			return nil
		})
	})
	if err != nil {
		return fmt.Errorf("bbolt scan err: %w", err)
	}
	log.Infof("Loaded %d proposal records from DB...", len(proposalsMap))

	// Fetch all vetted tokens.
	log.Infof("Fetching all proposal tokens...")
	tokens, err := db.fetchVettedTokensInventory()
	if err != nil {
		return err
	}

	// Filter new proposals to be fetched.
	var newTokens []string
	for _, token := range tokens {
		if _, ok := proposalsMap[token]; ok {
			continue
		}
		// New proposal found.
		newTokens = append(newTokens, token)
	}

	if len(newTokens) == 0 {
		log.Infof("No new proposals found.")
		return nil
	}

	// Fetch data for found tokens.
	log.Infof("Fetching data for %d new proposals...", len(newTokens))
	prs, err := db.fetchProposalsData(newTokens)
	if err != nil {
		return err
	}
	log.Infof("Obtained data for %d new proposals.", len(prs)) // always equal length?

	// Save proposals data in the db.
	return db.proposalsSave(prs)
}

// proposalsInProgressUpdate retrieves proposals with the vote status equal to
// unauthorized, authorized and started. Afterwards, it checks with newly
// fetched data if any of them need to be updated in the local DB.
func (db *ProposalsDB) proposalsInProgressUpdate() error {
	var propsInProgress []*pitypes.ProposalRecord
	err := db.dbP.View(func(tx *bolt.Tx) error {
		pb := tx.Bucket(proposalsBucket)
		if pb == nil {
			return nil
		}
		cb := tx.Bucket(chartsBucket)
		return pb.ForEach(func(k, v []byte) error {
			var p pitypes.ProposalRecord
			if err := json.Unmarshal(v, &p); err != nil {
				return err
			}
			switch p.VoteStatus {
			case ticketvotev1.VoteStatusUnauthorized,
				ticketvotev1.VoteStatusAuthorized,
				ticketvotev1.VoteStatusStarted:
				if cb != nil {
					if chartRaw := cb.Get(k); chartRaw != nil {
						var cd pitypes.ProposalChartData
						if err := json.Unmarshal(chartRaw, &cd); err != nil {
							return err
						}
						p.ChartData = &cd
					}
				}
				propsInProgress = append(propsInProgress, &p)
			}
			return nil
		})
	})
	if err != nil {
		return err
	}

	log.Infof("Fetching data for %d in-progress proposals...", len(propsInProgress))
	for _, prop := range propsInProgress {
		// Fetch fresh data for the proposal.
		proposals, err := db.fetchProposalsData([]string{prop.Token})
		if err != nil {
			return fmt.Errorf("fetchProposalsData failed with err: %w", err)
		}
		if len(proposals) == 0 {
			// fetchProposalsData skips a proposal with incomplete data from
			// politeia, and has logged why.
			log.Warnf("No data returned for in-progress proposal %v", prop.Token)
			continue
		}
		proposal := proposals[0]

		// Ticket vote results is an expensive API call, so we check
		// appropriate conditions to call it. Vote status needs to be started
		// for in progress proposals. Then we check the total votes to see
		// if any new votes has been cast. Then we check if chart data is nil,
		// which means first time fetching ticket vote data.
		if prop.VoteStatus == ticketvotev1.VoteStatusStarted &&
			(prop.TotalVotes != proposal.TotalVotes || prop.ChartData == nil) {
			t0 := time.Now()
			log.Infof("Fetching vote results for proposal %v (status %v)...", prop.Token, recordsv1.RecordStatuses[prop.Status])
			voteResults, err := db.fetchTicketVoteResults(prop.Token)
			if err != nil {
				return fmt.Errorf("fetchTicketVoteResults failed with err: %w", err)
			}
			proposal.ChartData = voteResults
			log.Infof("Retrieved vote results for proposal %v in %v.", prop.Token, time.Since(t0))
		} else {
			// No new votes, so keep the existing chart data.
			proposal.ChartData = prop.ChartData
		}

		if prop.IsEqual(*proposal) {
			// No changes made to proposal, skip db call.
			continue
		}

		proposal.ID = prop.ID

		if err = db.updateProposal(proposal); err != nil {
			return fmt.Errorf("bbolt update failed with err: %w", err)
		}
	}

	return nil
}

// proposalsVoteResultsUpdate verifies if there is still a need to update vote
// results data for proposals with the vote status equal to finished, approved
// and rejected. This is the final sync between dcrdata and politeia servers
// for proposals with the final finished/approved/rejected vote status.
func (db *ProposalsDB) proposalsVoteResultsUpdate() error {
	// Get proposals that need to be synced
	var propsVotingComplete []*pitypes.ProposalRecord
	err := db.dbP.View(func(tx *bolt.Tx) error {
		pb := tx.Bucket(proposalsBucket)
		if pb == nil {
			return nil
		}
		return pb.ForEach(func(_, v []byte) error {
			var p pitypes.ProposalRecord
			if err := json.Unmarshal(v, &p); err != nil {
				return err
			}
			if p.Synced {
				return nil
			}
			switch p.VoteStatus {
			case ticketvotev1.VoteStatusFinished,
				ticketvotev1.VoteStatusApproved,
				ticketvotev1.VoteStatusRejected:
				propsVotingComplete = append(propsVotingComplete, &p)
			}
			return nil
		})
	})
	if err != nil {
		return err
	}

	// Update finished proposals that are not yet synced with the
	// latest vote results.
	for _, prop := range propsVotingComplete {
		t0 := time.Now()
		log.Infof("Fetching vote results for proposal %v (status %v)...", prop.Token, recordsv1.RecordStatuses[prop.Status])
		voteResults, err := db.fetchTicketVoteResults(prop.Token)
		if err != nil {
			return fmt.Errorf("fetchTicketVoteResults failed with err: %w", err)
		}
		prop.ChartData = voteResults
		prop.Synced = true

		if err = db.updateProposal(prop); err != nil {
			return fmt.Errorf("bbolt update failed with err: %w", err)
		}
		log.Infof("Retrieved vote results for proposal %v in %v.", prop.Token, time.Since(t0))
	}

	return nil
}
