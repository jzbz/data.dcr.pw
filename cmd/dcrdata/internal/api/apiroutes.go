// Copyright (c) 2018-2022, The Decred developers
// Copyright (c) 2017, The dcrdata developers
// See LICENSE for details.

package api

import (
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/decred/dcrd/blockchain/standalone/v2"
	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrd/dcrutil/v4"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/rpcclient/v8"
	"github.com/decred/dcrd/txscript/v4/stdaddr"
	"github.com/decred/dcrd/txscript/v4/stdscript"
	"github.com/decred/dcrd/wire"

	m "github.com/decred/dcrdata/cmd/dcrdata/internal/middleware"
	"github.com/decred/dcrdata/exchanges/v3"
	"github.com/decred/dcrdata/gov/v6/agendas"
	"github.com/decred/dcrdata/gov/v6/politeia"
	apitypes "github.com/decred/dcrdata/v8/api/types"
	"github.com/decred/dcrdata/v8/db/cache"
	"github.com/decred/dcrdata/v8/db/dbtypes"
	"github.com/decred/dcrdata/v8/txhelpers"
)

// maxBlockRangeCount is the maximum number of blocks that can be requested at
// once.
const maxBlockRangeCount = 1000

// DataSource specifies an interface for advanced data collection using the
// auxiliary DB (e.g. PostgreSQL).
type DataSource interface {
	GetHeight(ctx context.Context) (int64, error)
	GetBestBlockHash(ctx context.Context) (string, error)
	GetBlockHash(ctx context.Context, idx int64) (string, error)
	GetBlockHeight(ctx context.Context, hash string) (int64, error)
	GetBlockByHash(context.Context, string) (*wire.MsgBlock, error)
	SpendingTransaction(ctx context.Context, fundingTx string, vout uint32) (string, uint32, error)
	SpendingTransactions(ctx context.Context, fundingTxID string) ([]string, []uint32, []uint32, error)
	AddressHistory(ctx context.Context, address string, N, offset int64, txnType dbtypes.AddrTxnViewType) ([]*dbtypes.AddressRow, *dbtypes.AddressBalance, error)
	FillAddressTransactions(ctx context.Context, addrInfo *dbtypes.AddressInfo) error
	AddressTransactionDetails(ctx context.Context, addr string, count, skip int64,
		txnType dbtypes.AddrTxnViewType) (*apitypes.Address, error)
	AddressTotals(ctx context.Context, address string) (*apitypes.AddressTotals, error)
	VotesInBlock(ctx context.Context, hash string) (int16, error)
	TxHistoryData(ctx context.Context, address string, addrChart dbtypes.HistoryChart,
		chartGroupings dbtypes.TimeBasedGrouping) (*dbtypes.ChartsData, error)
	TreasuryBalance(context.Context) (*dbtypes.TreasuryBalance, error)
	BinnedTreasuryIO(ctx context.Context, chartGroupings dbtypes.TimeBasedGrouping) (*dbtypes.ChartsData, error)
	TicketPoolVisualization(ctx context.Context, interval dbtypes.TimeBasedGrouping) (
		*dbtypes.PoolTicketsData, *dbtypes.PoolTicketsData, *dbtypes.PoolTicketsData, int64, error)
	AgendaVotes(ctx context.Context, agendaID string, chartType int) (*dbtypes.AgendaVoteChoices, error)
	AddressRowsCompact(ctx context.Context, address string) ([]*dbtypes.AddressRowCompact, error)
	Height() int64
	IsDCP0010Active(height int64) bool
	IsDCP0011Active(height int64) bool
	IsDCP0012Active(height int64) bool
	AllAgendas() (map[string]dbtypes.MileStone, error)
	GetTicketInfo(ctx context.Context, txid string) (*apitypes.TicketInfo, error)
	PowerlessTickets(context.Context) (*apitypes.PowerlessTickets, error)
	GetStakeInfoExtendedByHash(ctx context.Context, hash string) *apitypes.StakeInfoExtended
	GetStakeInfoExtendedByHeight(ctx context.Context, idx int) *apitypes.StakeInfoExtended
	GetPoolInfo(ctx context.Context, idx int) *apitypes.TicketPoolInfo
	// GetPoolInfoByHash(hash string) *apitypes.TicketPoolInfo
	GetPoolInfoRange(ctx context.Context, idx0, idx1 int) []apitypes.TicketPoolInfo
	GetPoolValAndSizeRange(ctx context.Context, idx0, idx1 int) ([]float64, []uint32)
	GetPool(idx int64) ([]string, error)
	CurrentCoinSupply(context.Context) *apitypes.CoinSupply
	GetHeader(idx int) *chainjson.GetBlockHeaderVerboseResult
	GetBlockHeaderByHash(ctx context.Context, hash string) (*wire.BlockHeader, error)
	GetBlockVerboseByHash(ctx context.Context, hash string, verboseTx bool) *chainjson.GetBlockVerboseResult
	GetAPITransaction(ctx context.Context, txid *chainhash.Hash) *apitypes.Tx
	GetTransactionHex(ctx context.Context, txid *chainhash.Hash) string
	GetTrimmedTransaction(ctx context.Context, txid *chainhash.Hash) *apitypes.TrimmedTx
	GetVoteInfo(ctx context.Context, txid *chainhash.Hash) (*apitypes.VoteInfo, error)
	GetVoteVersionInfo(ctx context.Context, ver uint32) (*chainjson.GetVoteInfoResult, error)
	GetStakeVersionsLatest(context.Context) (*chainjson.StakeVersions, error)
	GetAllTxIn(ctx context.Context, txid *chainhash.Hash) []*apitypes.TxIn
	GetAllTxOut(ctx context.Context, txid *chainhash.Hash) []*apitypes.TxOut
	GetTransactionsForBlockByHash(ctx context.Context, hash string) *apitypes.BlockTransactions
	GetStakeDiffEstimates(context.Context) *apitypes.StakeDiff
	GetSummary(ctx context.Context, idx int) *apitypes.BlockDataBasic
	GetSummaryRange(ctx context.Context, idx0, idx1 int) []*apitypes.BlockDataBasic
	GetSummaryRangeStepped(ctx context.Context, idx0, idx1, step int) []*apitypes.BlockDataBasic
	GetSummaryByHash(ctx context.Context, hash string, withTxTotals bool) *apitypes.BlockDataBasic
	GetBestBlockSummary(context.Context) *apitypes.BlockDataBasic
	GetBlockSize(ctx context.Context, idx int) (int32, error)
	GetBlockSizeRange(ctx context.Context, idx0, idx1 int) ([]int32, error)
	GetSDiff(ctx context.Context, idx int) float64
	GetSDiffRange(ctx context.Context, idx0, idx1 int) []float64
	GetMempoolSSTxSummary() *apitypes.MempoolTicketFeeInfo
	GetMempoolSSTxFeeRates(N int) *apitypes.MempoolTicketFees
	GetMempoolSSTxDetails(N int) *apitypes.MempoolTicketDetails
	GetAddressTransactionsRawWithSkip(ctx context.Context, addr string, count, skip int) []*apitypes.AddressTxRaw
	GetMempoolPriceCountTime() *apitypes.PriceCountTime
}

const (
	// maxCSVDownloadReqPerSec caps per-IP CSV download rate on /download/*.
	maxCSVDownloadReqPerSec = 2

	// maxConcurrentCSVDownloads caps simultaneous address CSV exports.
	maxConcurrentCSVDownloads = 4

	// maxConcurrentTicketPoolFull caps simultaneous /stake/pool/.../full calls.
	maxConcurrentTicketPoolFull = 2

	// maxTicketPoolHistoryDepth restricts /stake/pool/b/{idx}/full to recent
	// heights so callers cannot thrash the global TicketPool cursor across
	// hundreds of thousands of historical blocks.
	maxTicketPoolHistoryDepth = 2048

	chartDownsampleMinPoints       = 200
	chartDownsampleMaxPoints       = 1000
	chartDownsampleStep            = 100
	maxChartDownsampleCacheEntries = 256
)

type downsampleCacheKey struct {
	chartType string
	bin       string
	axis      string
	maxPoints int
}

type chartDownsampleCache struct {
	mtx     sync.Mutex
	height  uint32
	entries map[downsampleCacheKey][]byte
}

func (dc *chartDownsampleCache) get(height uint32, key downsampleCacheKey) ([]byte, bool) {
	dc.mtx.Lock()
	defer dc.mtx.Unlock()
	if dc.height != height || dc.entries == nil {
		return nil, false
	}
	b, ok := dc.entries[key]
	return b, ok
}

func (dc *chartDownsampleCache) set(height uint32, key downsampleCacheKey, data []byte) {
	dc.mtx.Lock()
	defer dc.mtx.Unlock()
	if dc.height != height || dc.entries == nil {
		dc.height = height
		dc.entries = make(map[downsampleCacheKey][]byte)
	}
	if len(dc.entries) >= maxChartDownsampleCacheEntries {
		if _, exists := dc.entries[key]; !exists {
			return
		}
	}
	dc.entries[key] = data
}

func snapChartMaxPoints(n int) int {
	if n <= chartDownsampleMinPoints {
		return chartDownsampleMinPoints
	}
	if n >= chartDownsampleMaxPoints {
		return chartDownsampleMaxPoints
	}
	return ((n + chartDownsampleStep/2) / chartDownsampleStep) * chartDownsampleStep
}

// dcrdata application context used by all route handlers
type appContext struct {
	nodeClient  *rpcclient.Client
	Params      *chaincfg.Params
	DataSource  DataSource
	Status      *apitypes.Status
	xcBot       *exchanges.ExchangeBot
	AgendaDB    *agendas.AgendaDB
	ProposalsDB *politeia.ProposalsDB
	maxCSVAddrs int
	charts      *cache.ChartData

	treasuryChart   *treasuryChartCache
	downsampleCache chartDownsampleCache
	csvSem          chan struct{}
	ticketPoolSem   chan struct{}
}

// AppContextConfig is the configuration for the appContext and the only
// argument to its constructor.
type AppContextConfig struct {
	Client            *rpcclient.Client
	Params            *chaincfg.Params
	DataSource        DataSource
	XcBot             *exchanges.ExchangeBot
	AgendasDBInstance *agendas.AgendaDB
	ProposalsDB       *politeia.ProposalsDB
	MaxAddrs          int
	Charts            *cache.ChartData
	AppVer            string
}

// NewContext constructs a new appContext from the RPC client and database, and
// JSON indentation string.
func NewContext(cfg *AppContextConfig) *appContext {
	conns, _ := cfg.Client.GetConnectionCount(context.TODO())
	nodeHeight, _ := cfg.Client.GetBlockCount(context.TODO())

	// DataSource is an interface that could have a value of pointer type.
	if cfg.DataSource == nil || reflect.ValueOf(cfg.DataSource).IsNil() {
		log.Errorf("NewContext: a DataSource is required.")
		return nil
	}

	return &appContext{
		nodeClient:    cfg.Client,
		Params:        cfg.Params,
		DataSource:    cfg.DataSource,
		xcBot:         cfg.XcBot,
		AgendaDB:      cfg.AgendasDBInstance,
		ProposalsDB:   cfg.ProposalsDB,
		Status:        apitypes.NewStatus(uint32(nodeHeight), conns, APIVersion, cfg.AppVer, cfg.Params.Name),
		maxCSVAddrs:   cfg.MaxAddrs,
		charts:        cfg.Charts,
		treasuryChart: &treasuryChartCache{},
		csvSem:        make(chan struct{}, maxConcurrentCSVDownloads),
		ticketPoolSem: make(chan struct{}, maxConcurrentTicketPoolFull),
	}
}

func (c *appContext) updateNodeConnections(ctx context.Context) error {
	nodeConnections, err := c.nodeClient.GetConnectionCount(ctx)
	if err != nil {
		// Assume there arr no connections if RPC had an error.
		c.Status.SetConnections(0)
		return fmt.Errorf("failed to get connection count: %v", err)
	}

	// Before updating connections, get the previous connection count.
	prevConnections := c.Status.NodeConnections()

	c.Status.SetConnections(nodeConnections)
	if nodeConnections == 0 {
		return nil
	}

	// Detect if the node's peer connections were just restored.
	if prevConnections != 0 {
		// Status.ready may be false, but since connections were not lost and
		// then recovered, it is not our job to check other readiness factors.
		return nil
	}

	// Check the reconnected node's best block, and update Status.height.
	_, nodeHeight, err := c.nodeClient.GetBestBlock(ctx)
	if err != nil {
		c.Status.SetReady(false)
		return fmt.Errorf("node: getbestblock failed: %v", err)
	}

	// Update Status.height with current node height. This also sets
	// Status.ready according to the previously-set Status.dbHeight.
	c.Status.SetHeight(uint32(nodeHeight))

	return nil
}

// UpdateNodeHeight updates the Status height. This method satisfies
// notification.BlockHandlerLite.
func (c *appContext) UpdateNodeHeight(height uint32, _ string) error {
	c.Status.SetHeight(height)
	return nil
}

// StatusNtfnHandler keeps the appContext's Status up-to-date with changes in
// node and DB status.
func (c *appContext) StatusNtfnHandler(ctx context.Context, wg *sync.WaitGroup, wireHeightChan chan uint32) {
	defer wg.Done()
	// Check the node connection count periodically.
	rpcCheckTicker := time.NewTicker(5 * time.Second)
out:
	for {
	keepon:
		select {
		case <-rpcCheckTicker.C:
			if err := c.updateNodeConnections(ctx); err != nil {
				log.Warn("updateNodeConnections: ", err)
				break keepon
			}

		case height, ok := <-wireHeightChan:
			if !ok {
				log.Warnf("Block connected channel closed.")
				break out
			}

			if c.DataSource == nil {
				panic("BlockData DataSourceLite is nil")
			}

			summary := c.DataSource.GetBestBlockSummary(ctx)
			if summary == nil {
				log.Errorf("BlockData summary is nil for height %d.", height)
				break keepon
			}

			c.Status.DBUpdate(height, summary.Time.UNIX())

			bdHeight, err := c.DataSource.GetHeight(ctx)
			// Catch certain pathological conditions.
			switch {
			case err != nil:
				log.Errorf("GetHeight failed: %v", err)
			case (height != uint32(bdHeight)) || (height != summary.Height):
				log.Errorf("New DB height (%d) and stored block data (%d, %d) are not consistent.",
					height, bdHeight, summary.Height)
			case bdHeight < 0:
				log.Warnf("DB empty (height = %d)", bdHeight)
			default:
				// If DB height agrees with node height, then we're ready.
				break keepon
			}

			c.Status.SetReady(false)

		case <-ctx.Done():
			log.Debugf("Got quit signal. Exiting block connected handler for STATUS monitor.")
			rpcCheckTicker.Stop()
			break out
		}
	}
}

// root is a http.Handler intended for the API root path. This essentially
// provides a heartbeat, and no information about the application status.
func (c *appContext) root(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, "dcrdata api running")
}

func writeJSON(w http.ResponseWriter, thing interface{}, indent string) {
	writeJSONWithStatus(w, thing, http.StatusOK, indent)
}

func writeJSONWithStatus(w http.ResponseWriter, thing interface{}, code int, indent string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", indent)
	if err := encoder.Encode(thing); err != nil {
		apiLog.Infof("JSON encode error: %v", err)
	}
}

// writeJSONBytes prepares the headers for pre-encoded JSON and writes the JSON
// bytes.
func writeJSONBytes(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, err := w.Write(data)
	if err != nil {
		apiLog.Warnf("ResponseWriter.Write error: %v", err)
	}
}

func getVoteVersionQuery(r *http.Request) (int32, string, error) {
	verLatest := int64(m.GetLatestVoteVersionCtx(r))
	voteVersion := r.URL.Query().Get("version")
	if voteVersion == "" {
		return int32(verLatest), voteVersion, nil
	}

	ver, err := strconv.ParseInt(voteVersion, 10, 32)
	if err != nil {
		return -1, voteVersion, err
	}
	if ver < 0 {
		return -1, voteVersion, fmt.Errorf("negative vote version %d", ver)
	}
	if ver > verLatest {
		ver = verLatest
	}

	return int32(ver), voteVersion, nil
}

func (c *appContext) status(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, c.Status.API(), m.GetIndentCtx(r))
}

func (c *appContext) statusHappy(w http.ResponseWriter, r *http.Request) {
	happy := c.Status.Happy()
	statusCode := http.StatusOK
	if !happy.Happy {
		// For very simple health checks, set the status code.
		statusCode = http.StatusServiceUnavailable
	}
	writeJSONWithStatus(w, happy, statusCode, m.GetIndentCtx(r))
}

func (c *appContext) coinSupply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	supply := c.DataSource.CurrentCoinSupply(ctx)
	if supply == nil {
		apiLog.Error("Unable to get coin supply.")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, supply, m.GetIndentCtx(r))
}

func (c *appContext) coinSupplyCirculating(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var dcr bool
	if dcrParam := r.URL.Query().Get("dcr"); dcrParam != "" {
		var err error
		dcr, err = strconv.ParseBool(dcrParam)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
	}

	supply := c.DataSource.CurrentCoinSupply(ctx)
	if supply == nil {
		apiLog.Error("Unable to get coin supply.")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	if dcr {
		coinSupply := dcrutil.Amount(supply.Mined).ToCoin()
		writeJSONBytes(w, []byte(strconv.FormatFloat(coinSupply, 'f', 8, 64)))
		return
	}

	writeJSONBytes(w, []byte(strconv.FormatInt(supply.Mined, 10)))
}

func (c *appContext) currentHeight(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := io.WriteString(w, strconv.Itoa(int(c.Status.Height()))); err != nil {
		apiLog.Infof("failed to write height response: %v", err)
	}
}

func (c *appContext) getBlockHeight(w http.ResponseWriter, r *http.Request) {
	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		apiLog.Debugf("getBlockHeight: getBlockHeightCtx failed: %v", err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := io.WriteString(w, strconv.Itoa(int(idx))); err != nil {
		apiLog.Infof("failed to write height response: %v", err)
	}
}

func (c *appContext) getBlockHash(w http.ResponseWriter, r *http.Request) {
	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		apiLog.Debugf("getBlockHash: %v", err)
		http.Error(w, http.StatusText(422), 422)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := io.WriteString(w, hash); err != nil {
		apiLog.Infof("failed to write height response: %v", err)
	}
}

func (c *appContext) getBlockSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var withTxTotals bool
	if txTotalsParam := r.URL.Query().Get("txtotals"); txTotalsParam != "" {
		b, err := strconv.ParseBool(txTotalsParam)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}

		withTxTotals = b
	}

	// Attempt to get hash of block set by hash or (fallback) height set on
	// path.
	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockSummary := c.DataSource.GetSummaryByHash(ctx, hash, withTxTotals)
	if blockSummary == nil {
		apiLog.Errorf("Unable to get block %s summary", hash)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blockSummary, m.GetIndentCtx(r))
}

func (c *appContext) getBlockTransactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockTransactions := c.DataSource.GetTransactionsForBlockByHash(ctx, hash)
	if blockTransactions == nil {
		apiLog.Errorf("Unable to get block %s transactions", hash)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blockTransactions, m.GetIndentCtx(r))
}

func (c *appContext) getBlockTransactionsCount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockTransactions := c.DataSource.GetTransactionsForBlockByHash(ctx, hash)
	if blockTransactions == nil {
		apiLog.Errorf("Unable to get block %s transactions", hash)
		http.Error(w, http.StatusText(http.StatusInternalServerError),
			http.StatusInternalServerError)
		return
	}

	counts := &apitypes.BlockTransactionCounts{
		Tx:  len(blockTransactions.Tx),
		STx: len(blockTransactions.STx),
	}
	writeJSON(w, counts, m.GetIndentCtx(r))
}

func (c *appContext) getBlockHeader(w http.ResponseWriter, r *http.Request) {
	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockHeader := c.DataSource.GetHeader(int(idx))
	if blockHeader == nil {
		apiLog.Errorf("Unable to get block %d header", idx)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blockHeader, m.GetIndentCtx(r))
}

func (c *appContext) getBlockRaw(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	msgBlock, err := c.DataSource.GetBlockByHash(ctx, hash)
	if err != nil {
		apiLog.Errorf("Unable to get block %s: %v", hash, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	var hexString strings.Builder
	hexString.Grow(msgBlock.SerializeSize())
	err = msgBlock.Serialize(hex.NewEncoder(&hexString))
	if err != nil {
		apiLog.Errorf("Unable to serialize block %s: %v", hash, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockRaw := &apitypes.BlockRaw{
		Height: msgBlock.Header.Height,
		Hash:   hash,
		Hex:    hexString.String(),
	}

	writeJSON(w, blockRaw, m.GetIndentCtx(r))
}

func (c *appContext) getBlockHeaderRaw(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockHeader, err := c.DataSource.GetBlockHeaderByHash(ctx, hash)
	if err != nil {
		apiLog.Errorf("Unable to get block %s: %v", hash, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	var hexString strings.Builder
	err = blockHeader.Serialize(hex.NewEncoder(&hexString))
	if err != nil {
		apiLog.Errorf("Unable to serialize block %s: %v", hash, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockRaw := &apitypes.BlockRaw{
		Height: blockHeader.Height,
		Hash:   hash,
		Hex:    hexString.String(),
	}

	writeJSON(w, blockRaw, m.GetIndentCtx(r))
}

func (c *appContext) getBlockVerbose(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockVerbose := c.DataSource.GetBlockVerboseByHash(ctx, hash, false)
	if blockVerbose == nil {
		apiLog.Errorf("Unable to get block %s", hash)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blockVerbose, m.GetIndentCtx(r))
}

func (c *appContext) getVoteInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	ver, verStr, err := getVoteVersionQuery(r)
	if err != nil || ver < 0 {
		apiLog.Errorf("Unable to get vote info for stake version %s", verStr)
		http.Error(w, "Unable to get vote info for stake version "+html.EscapeString(verStr), 422)
		return
	}
	voteVersionInfo, err := c.DataSource.GetVoteVersionInfo(ctx, uint32(ver))
	if err != nil || voteVersionInfo == nil {
		apiLog.Errorf("Unable to get vote version %d info: %v", ver, err)
		http.Error(w, "Unable to get vote info for stake version "+html.EscapeString(verStr), 422)
		return
	}
	writeJSON(w, voteVersionInfo, m.GetIndentCtx(r))
}

// setOutputSpends retrieves spending transaction information for each output of
// the specified transaction. This sets the vouts[i].Spend fields for each
// output that is spent. For unspent outputs, the Spend field remains a nil
// pointer.
func (c *appContext) setOutputSpends(ctx context.Context, txid string, vouts []apitypes.Vout) error {
	// For each output of this transaction, look up any spending transactions,
	// and the index of the spending transaction input.
	spendHashes, spendVinInds, voutInds, err := c.DataSource.SpendingTransactions(ctx, txid)
	if dbtypes.IsTimeoutErr(err) {
		return fmt.Errorf("SpendingTransactions: %v", err)
	}
	if err != nil && !errors.Is(err, dbtypes.ErrNoResult) {
		return fmt.Errorf("unable to get spending transaction info for outputs of %s", txid)
	}
	if len(voutInds) > len(vouts) {
		return fmt.Errorf("invalid spending transaction data for %s", txid)
	}
	for i, vout := range voutInds {
		if int(vout) >= len(vouts) {
			return fmt.Errorf("invalid spending transaction data (%s:%d)", txid, vout)
		}
		vouts[vout].Spend = &apitypes.TxInputID{
			Hash:  spendHashes[i],
			Index: spendVinInds[i],
		}
	}
	return nil
}

// setTxSpends retrieves spending transaction information for each output of the
// given transaction. This sets the tx.Vout[i].Spend fields for each output that
// is spent. For unspent outputs, the Spend field remains a nil pointer.
func (c *appContext) setTxSpends(ctx context.Context, tx *apitypes.Tx) error {
	return c.setOutputSpends(ctx, tx.TxID, tx.Vout)
}

// setTrimmedTxSpends is like setTxSpends except that it operates on a TrimmedTx
// instead of a Tx.
func (c *appContext) setTrimmedTxSpends(ctx context.Context, tx *apitypes.TrimmedTx) error {
	return c.setOutputSpends(ctx, tx.TxID, tx.Vout)
}

// getTransaction handles the /tx/{txid} API endpoint.
func (c *appContext) getTransaction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Look up any spending transactions for each output of this transaction
	// when the client requests spends with the URL query ?spends=true.
	var withSpends bool
	if spendParam := r.URL.Query().Get("spends"); spendParam != "" {
		b, err := strconv.ParseBool(spendParam)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}

		withSpends = b
	}

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	tx := c.DataSource.GetAPITransaction(ctx, txid)
	if tx == nil {
		apiLog.Errorf("Unable to get transaction %s", txid)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	if withSpends {
		if err := c.setTxSpends(ctx, tx); err != nil {
			errStr := html.EscapeString(err.Error())
			apiLog.Errorf("Unable to get spending transaction info for outputs of %s: %q", txid, errStr)
			http.Error(w, http.StatusText(http.StatusInternalServerError),
				http.StatusInternalServerError)
			return
		}
	}

	writeJSON(w, tx, m.GetIndentCtx(r))
}

func (c *appContext) getTransactionHex(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	hex := c.DataSource.GetTransactionHex(ctx, txid)

	fmt.Fprint(w, hex)
}

func (c *appContext) getDecodedTx(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Look up any spending transactions for each output of this transaction
	// when the client requests spends with the URL query ?spends=true.
	var withSpends bool
	if spendParam := r.URL.Query().Get("spends"); spendParam != "" {
		b, err := strconv.ParseBool(spendParam)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}

		withSpends = b
	}

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	tx := c.DataSource.GetTrimmedTransaction(ctx, txid)
	if tx == nil {
		apiLog.Errorf("Unable to get transaction %s", txid)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	if withSpends {
		if err := c.setTrimmedTxSpends(ctx, tx); err != nil {
			apiLog.Errorf("Unable to get spending transaction info for outputs of %s: %v", txid, err)
			http.Error(w, http.StatusText(http.StatusInternalServerError),
				http.StatusInternalServerError)
			return
		}
	}

	writeJSON(w, tx, m.GetIndentCtx(r))
}

// getTxSwapsInfo checks the inputs and outputs of the specified transaction for
// information about completed atomic swaps that were created and/or redeemed in
// the transaction.
func (c *appContext) getTxSwapsInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txHash, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	txid := txHash.String()

	tx, err := c.nodeClient.GetRawTransaction(ctx, txHash)
	if err != nil {
		apiLog.Errorf("Unable to get transaction %s: %v", txHash, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}
	msgTx := tx.MsgTx()

	// Check if tx is a stake tree tx or coinbase tx and return empty swap info.
	if txhelpers.IsStakeTx(msgTx) || txhelpers.IsCoinBaseTx(msgTx) {
		noSwaps := &txhelpers.TxAtomicSwaps{
			TxID:  txHash.String(),
			Found: "No created or redeemed swaps in tx",
		}
		writeJSON(w, noSwaps, m.GetIndentCtx(r))
		return
	}

	// Fetch spending info for this tx if there is at least 1 p2sh output.
	// P2SH outputs may be contracts and the spending input sig is required
	// to know for sure.
	var maybeHasContracts bool
	for _, vout := range msgTx.TxOut {
		if stdscript.IsScriptHashScript(vout.Version, vout.PkScript) {
			maybeHasContracts = true
			break
		}
	}

	outputSpenders := make(map[uint32]*txhelpers.OutputSpenderTxOut)
	if maybeHasContracts {
		spendingTxHashes, spendingTxVinInds, voutInds, err := c.DataSource.SpendingTransactions(ctx, txid)
		if err != nil {
			apiLog.Errorf("Unable to retrieve spending transactions for %s: %v", txid, err)
			http.Error(w, http.StatusText(422), 422)
			return
		}
		fetched := make(map[string]*wire.MsgTx)
		for i, voutIndex := range voutInds {
			if int(voutIndex) >= len(msgTx.TxOut) {
				apiLog.Errorf("Invalid spending transactions data for %s: vout index %d out of range", txid, voutIndex)
				http.Error(w, http.StatusText(422), 422)
				return
			}
			if !stdscript.IsScriptHashScript(msgTx.TxOut[voutIndex].Version, msgTx.TxOut[voutIndex].PkScript) {
				// only retrieve spending tx for p2sh outputs
				continue
			}
			spendingTxHash, spendingInputIndex := spendingTxHashes[i], spendingTxVinInds[i]
			spendingMsgTx, ok := fetched[spendingTxHash]
			if !ok {
				txhash, err := chainhash.NewHashFromStr(spendingTxHash)
				if err != nil {
					apiLog.Errorf("Invalid spending transaction hash %s for %s: %v", spendingTxHash, txid, err)
					http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
					return
				}
				spendingTx, err := c.nodeClient.GetRawTransaction(ctx, txhash)
				if err != nil {
					apiLog.Errorf("Unable to get transaction %s: %v", spendingTxHash, err)
					http.Error(w, http.StatusText(422), 422)
					return
				}
				spendingMsgTx = spendingTx.MsgTx()
				fetched[spendingTxHash] = spendingMsgTx
			}
			outputSpenders[voutIndex] = &txhelpers.OutputSpenderTxOut{
				Tx:  spendingMsgTx,
				Vin: spendingInputIndex,
			}
		}
	}

	swapsData, err := txhelpers.MsgTxAtomicSwapsInfo(msgTx, outputSpenders, c.Params)
	if err != nil {
		apiLog.Errorf("Unable to get atomic swap info for transaction %v: %v", txid, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}
	var swapsInfo *txhelpers.TxAtomicSwaps
	if swapsData == nil {
		swapsInfo = &txhelpers.TxAtomicSwaps{
			TxID: txid,
		}
	} else {
		swapsInfo = swapsData.ToAPI()
	}
	if swapsInfo.Found == "" {
		swapsInfo.Found = "No created or redeemed swaps in tx"
	}
	writeJSON(w, swapsInfo, m.GetIndentCtx(r))
}

// getTransactions handles the /txns POST API endpoint.
// maxConcurrentBatchTxns limits how many POST /txs and /txs/trimmed requests
// may be fetching their transactions at once. Each request looks up as many as
// middleware's maxTxnsPerPost transactions one at a time, mostly from dcrd, so
// the per-client rate limit alone does not bound the load that many concurrent
// batches put on the node.
const maxConcurrentBatchTxns = 4

var batchTxnsSem = make(chan struct{}, maxConcurrentBatchTxns)

// acquireBatchTxns waits for a batch transaction slot, returning a function
// that releases it. If ctx is done first, it writes 503 Service Unavailable and
// returns nil.
func acquireBatchTxns(ctx context.Context, w http.ResponseWriter) (release func()) {
	select {
	case batchTxnsSem <- struct{}{}:
		return func() { <-batchTxnsSem }
	case <-ctx.Done():
		http.Error(w, http.StatusText(http.StatusServiceUnavailable),
			http.StatusServiceUnavailable)
		return nil
	}
}

func (c *appContext) getTransactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Look up any spending transactions for each output of this transaction
	// when the client requests spends with the URL query ?spends=true.
	var withSpends bool
	if spendParam := r.URL.Query().Get("spends"); spendParam != "" {
		b, err := strconv.ParseBool(spendParam)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}

		withSpends = b
	}

	txids, err := m.GetTxnsCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	release := acquireBatchTxns(ctx, w)
	if release == nil {
		return
	}
	defer release()

	txns := make([]*apitypes.Tx, 0, len(txids))
	for i := range txids {
		tx := c.DataSource.GetAPITransaction(ctx, txids[i])
		if tx == nil {
			apiLog.Errorf("Unable to get transaction %s", txids[i])
			http.Error(w, http.StatusText(422), 422)
			return
		}

		if withSpends {
			if err := c.setTxSpends(ctx, tx); err != nil {
				apiLog.Errorf("Unable to get spending transaction info for outputs of %s: %v",
					txids[i], err)
				http.Error(w, http.StatusText(http.StatusInternalServerError),
					http.StatusInternalServerError)
				return
			}
		}

		txns = append(txns, tx)
	}

	writeJSON(w, txns, m.GetIndentCtx(r))
}

func (c *appContext) getDecodedTransactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txids, err := m.GetTxnsCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	release := acquireBatchTxns(ctx, w)
	if release == nil {
		return
	}
	defer release()

	txns := make([]*apitypes.TrimmedTx, 0, len(txids))
	for i := range txids {
		tx := c.DataSource.GetTrimmedTransaction(ctx, txids[i])
		if tx == nil {
			apiLog.Errorf("Unable to get transaction %v", txids[i])
			http.Error(w, http.StatusText(422), 422)
			return
		}
		txns = append(txns, tx)
	}

	writeJSON(w, txns, m.GetIndentCtx(r))
}

func (c *appContext) getTxVoteInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	vinfo, err := c.DataSource.GetVoteInfo(ctx, txid)
	if err != nil {
		err = fmt.Errorf("unable to get vote info for tx %v: %v",
			txid, err)
		apiLog.Error(err)
		errStr := html.EscapeString(err.Error())
		http.Error(w, errStr, 422)
		return
	}
	writeJSON(w, vinfo, m.GetIndentCtx(r))
}

// For /tx/{txid}/tinfo
func (c *appContext) getTxTicketInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	tinfo, err := c.DataSource.GetTicketInfo(ctx, txid.String())
	if err != nil {
		if errors.Is(err, dbtypes.ErrNoResult) {
			http.Error(w, "ticket not found", http.StatusNotFound)
			return
		}
		err = fmt.Errorf("unable to get ticket info for tx %v: %w", txid, err)
		apiLog.Error(err)
		errStr := html.EscapeString(err.Error())
		http.Error(w, errStr, 422)
		return
	}
	writeJSON(w, tinfo, m.GetIndentCtx(r))
}

// getTransactionInputs serves []TxIn
func (c *appContext) getTransactionInputs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	allTxIn := c.DataSource.GetAllTxIn(ctx, txid)
	// allTxIn may be empty, but not a nil slice
	if allTxIn == nil {
		apiLog.Errorf("Unable to get all TxIn for transaction %s", txid)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, allTxIn, m.GetIndentCtx(r))
}

// getTransactionInput serves TxIn[i]
func (c *appContext) getTransactionInput(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	index := m.GetTxIOIndexCtx(r)
	if index < 0 {
		http.NotFound(w, r)
		//http.Error(w, http.StatusText(422), 422)
		return
	}

	allTxIn := c.DataSource.GetAllTxIn(ctx, txid)
	// allTxIn may be empty, but not a nil slice
	if allTxIn == nil {
		apiLog.Warnf("Unable to get all TxIn for transaction %s", txid)
		http.NotFound(w, r)
		return
	}

	if len(allTxIn) <= index {
		apiLog.Debugf("Index %d larger than []TxIn length %d", index, len(allTxIn))
		http.NotFound(w, r)
		return
	}

	writeJSON(w, *allTxIn[index], m.GetIndentCtx(r))
}

// getTransactionOutputs serves []TxOut
func (c *appContext) getTransactionOutputs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	allTxOut := c.DataSource.GetAllTxOut(ctx, txid)
	// allTxOut may be empty, but not a nil slice
	if allTxOut == nil {
		apiLog.Errorf("Unable to get all TxOut for transaction %s", txid)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, allTxOut, m.GetIndentCtx(r))
}

// getTransactionOutput serves TxOut[i]
func (c *appContext) getTransactionOutput(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	txid, err := m.GetTxIDCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	index := m.GetTxIOIndexCtx(r)
	if index < 0 {
		http.NotFound(w, r)
		return
	}

	allTxOut := c.DataSource.GetAllTxOut(ctx, txid)
	// allTxOut may be empty, but not a nil slice
	if allTxOut == nil {
		apiLog.Errorf("Unable to get all TxOut for transaction %s", txid)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	if len(allTxOut) <= index {
		apiLog.Debugf("Index %d larger than []TxOut length %d", index, len(allTxOut))
		http.NotFound(w, r)
		return
	}

	writeJSON(w, *allTxOut[index], m.GetIndentCtx(r))
}

// getBlockStakeInfoExtendedByHash retrieves the apitype.StakeInfoExtended
// for the given blockhash
func (c *appContext) getBlockStakeInfoExtendedByHash(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	stakeinfo := c.DataSource.GetStakeInfoExtendedByHash(ctx, hash)
	if stakeinfo == nil {
		apiLog.Errorf("Unable to get block fee info for %s", hash)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, stakeinfo, m.GetIndentCtx(r))
}

// getBlockStakeInfoExtendedByHeight retrieves the apitype.StakeInfoExtended
// for the given blockheight on mainchain
func (c *appContext) getBlockStakeInfoExtendedByHeight(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	stakeinfo := c.DataSource.GetStakeInfoExtendedByHeight(ctx, int(idx))
	if stakeinfo == nil {
		apiLog.Errorf("Unable to get stake info for height %d", idx)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, stakeinfo, m.GetIndentCtx(r))
}

func (c *appContext) getStakeDiffSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	stakeDiff := c.DataSource.GetStakeDiffEstimates(ctx)
	if stakeDiff == nil {
		apiLog.Errorf("Unable to get stake diff info")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, stakeDiff, m.GetIndentCtx(r))
}

// Encodes apitypes.PowerlessTickets, which is missed or expired tickets sorted
// by revocation status.
func (c *appContext) getPowerlessTickets(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	tickets, err := c.DataSource.PowerlessTickets(ctx)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	writeJSON(w, tickets, m.GetIndentCtx(r))
}

func (c *appContext) getStakeDiffCurrent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	stakeDiff := c.DataSource.GetStakeDiffEstimates(ctx)
	if stakeDiff == nil {
		apiLog.Errorf("Unable to get stake diff info")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	stakeDiffCurrent := chainjson.GetStakeDifficultyResult{
		CurrentStakeDifficulty: stakeDiff.CurrentStakeDifficulty,
		NextStakeDifficulty:    stakeDiff.NextStakeDifficulty,
	}

	writeJSON(w, stakeDiffCurrent, m.GetIndentCtx(r))
}

func (c *appContext) getStakeDiffEstimates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	stakeDiff := c.DataSource.GetStakeDiffEstimates(ctx)
	if stakeDiff == nil {
		apiLog.Errorf("Unable to get stake diff info")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, stakeDiff.Estimates, m.GetIndentCtx(r))
}

func (c *appContext) getSSTxSummary(w http.ResponseWriter, r *http.Request) {
	sstxSummary := c.DataSource.GetMempoolSSTxSummary()
	if sstxSummary == nil {
		apiLog.Errorf("Unable to get SSTx info from mempool")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, sstxSummary, m.GetIndentCtx(r))
}

func (c *appContext) getSSTxFees(w http.ResponseWriter, r *http.Request) {
	N := m.GetNCtx(r)
	sstxFees := c.DataSource.GetMempoolSSTxFeeRates(N)
	if sstxFees == nil {
		apiLog.Errorf("Unable to get SSTx fees from mempool")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, sstxFees, m.GetIndentCtx(r))
}

func (c *appContext) getSSTxDetails(w http.ResponseWriter, r *http.Request) {
	N := m.GetNCtx(r)
	sstxDetails := c.DataSource.GetMempoolSSTxDetails(N)
	if sstxDetails == nil {
		apiLog.Errorf("Unable to get SSTx details from mempool")
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, sstxDetails, m.GetIndentCtx(r))
}

// getTicketPoolCharts pulls the initial data to populate the /ticketpool page
// charts.
func (c *appContext) getTicketPoolCharts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	timeChart, priceChart, outputsChart, height, err := c.DataSource.TicketPoolVisualization(ctx, dbtypes.AllGrouping)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("TicketPoolVisualization: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		apiLog.Errorf("Unable to get ticket pool charts: %v", err)
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}

	mp := c.DataSource.GetMempoolPriceCountTime()

	response := &apitypes.TicketPoolChartsData{
		ChartHeight:  uint64(height),
		TimeChart:    timeChart,
		PriceChart:   priceChart,
		OutputsChart: outputsChart,
		Mempool:      mp,
	}

	writeJSON(w, response, m.GetIndentCtx(r))
}

func (c *appContext) getTicketPoolByDate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	tp := m.GetTpCtx(r)
	// default to day if no grouping was sent
	if tp == "" {
		tp = "day"
	}

	// The db queries are fast enough that it makes sense to call
	// TicketPoolVisualization here even though it returns a lot of data not
	// needed by this request.
	interval := dbtypes.TimeGroupingFromStr(tp)
	if interval == dbtypes.UnknownGrouping {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	timeChart, _, _, height, err := c.DataSource.TicketPoolVisualization(ctx, interval)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("TicketPoolVisualization: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		apiLog.Errorf("Unable to get ticket pool by date: %v", err)
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}

	tpResponse := struct {
		Height    int64                    `json:"height"`
		TimeChart *dbtypes.PoolTicketsData `json:"time_chart"`
	}{
		height,
		timeChart, // purchase time distribution
	}

	writeJSON(w, tpResponse, m.GetIndentCtx(r))
}

func (c *appContext) getProposalChartData(w http.ResponseWriter, r *http.Request) {
	token := m.GetProposalTokenCtx(r)

	proposal, err := c.ProposalsDB.ProposalByToken(token)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("ProposalByToken: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		apiLog.Errorf("Unable to get proposal chart data for token %s : %v", token, err)
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity),
			http.StatusUnprocessableEntity)
		return
	}

	writeJSON(w, proposal.ChartData, m.GetIndentCtx(r))
}

func (c *appContext) getBlockSize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockSize, err := c.DataSource.GetBlockSize(ctx, int(idx))
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blockSize, "")
}

func (c *appContext) blockSubsidies(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	hash, err := c.getBlockHashCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	// Unless this is a mined block, assume all votes.
	numVotes := int16(c.Params.TicketsPerBlock)
	if hash != "" {
		var err error
		numVotes, err = c.DataSource.VotesInBlock(ctx, hash)
		if dbtypes.IsTimeoutErr(err) {
			apiLog.Errorf("VotesInBlock: %v", err)
			http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}

	ssv := standalone.SSVOriginal
	if c.DataSource.IsDCP0012Active(idx) {
		ssv = standalone.SSVDCP0012
	} else if c.DataSource.IsDCP0010Active(idx) {
		ssv = standalone.SSVDCP0010
	}
	work, stake, tax := txhelpers.RewardsAtBlock(idx, uint16(numVotes), c.Params, ssv)
	rewards := apitypes.BlockSubsidies{
		BlockNum:   idx,
		BlockHash:  hash,
		Work:       work,
		Stake:      stake,
		NumVotes:   numVotes,
		TotalStake: stake * int64(numVotes),
		Tax:        tax,
		Total:      work + stake*int64(numVotes) + tax,
	}

	writeJSON(w, rewards, m.GetIndentCtx(r))
}

func (c *appContext) getBlockRangeSize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	if idx0 < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	idx := m.GetBlockIndexCtx(r)
	if idx < 0 || idx < idx0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	blockSizes, err := c.DataSource.GetBlockSizeRange(ctx, idx0, idx)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blockSizes, "")
}

func (c *appContext) getBlockRangeSteppedSize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	if idx0 < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	idx := m.GetBlockIndexCtx(r)
	if idx0 < 0 || idx < idx0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	step := m.GetBlockStepCtx(r)
	if step <= 0 {
		http.Error(w, "Yeaaah, that step's not gonna work with me.", 422)
		return
	}

	blockSizesFull, err := c.DataSource.GetBlockSizeRange(ctx, idx0, idx)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	var blockSizes []int32
	if step == 1 {
		blockSizes = blockSizesFull
	} else if len(blockSizesFull) > 0 {
		numValues := (len(blockSizesFull)-1)/step + 1
		blockSizes = make([]int32, 0, numValues)
		for offset := 0; offset < len(blockSizesFull); {
			blockSizes = append(blockSizes, blockSizesFull[offset])
			if step >= len(blockSizesFull)-offset {
				break
			}
			offset += step
		}
		// it's the client's problem if offset doesn't go all the way to idx
	} else {
		blockSizes = []int32{}
	}

	writeJSON(w, blockSizes, "")
}

func (c *appContext) getBlockRangeSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	idx1 := m.GetBlockIndexCtx(r)

	low, high := idx0, idx1
	if idx0 > idx1 {
		low, high = idx1, idx0
	}
	if low < 0 || int64(high) > int64(c.Status.Height()) {
		http.Error(w, "invalid block range", http.StatusBadRequest)
		return
	}

	if high-low+1 > maxBlockRangeCount {
		http.Error(w, fmt.Sprintf("requested more than %d-block maximum", maxBlockRangeCount), http.StatusBadRequest)
		return
	}

	blocks := c.DataSource.GetSummaryRange(ctx, idx0, idx1)
	if blocks == nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blocks, m.GetIndentCtx(r))
}

func (c *appContext) getBlockRangeSteppedSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	idx1 := m.GetBlockIndexCtx(r)
	step := m.GetBlockStepCtx(r)
	if step <= 0 {
		http.Error(w, "Yeaaah, that step's not gonna work with me.", 422)
		return
	}

	low, high := idx0, idx1
	if idx0 > idx1 {
		low, high = idx1, idx0
	}
	if low < 0 || int64(high) > int64(c.Status.Height()) {
		http.Error(w, "invalid block range", http.StatusBadRequest)
		return
	}

	if (high-low)/step+1 > maxBlockRangeCount {
		http.Error(w, fmt.Sprintf("requested more than %d-block maximum", maxBlockRangeCount), http.StatusBadRequest)
		return
	}

	blocks := c.DataSource.GetSummaryRangeStepped(ctx, idx0, idx1, step)
	if blocks == nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, blocks, m.GetIndentCtx(r))
}

func (c *appContext) getTicketPool(w http.ResponseWriter, r *http.Request) {
	var sortPool bool
	if sortParam := r.URL.Query().Get("sort"); sortParam != "" {
		val, err := strconv.ParseBool(sortParam)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		sortPool = val
	}

	// getBlockHeightCtx falls back to try hash if height fails
	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	if c.Status != nil {
		tip := int64(c.Status.Height())
		if tip > maxTicketPoolHistoryDepth && idx < tip-maxTicketPoolHistoryDepth {
			http.Error(w, fmt.Sprintf("historical full ticket pool queries are limited to the most recent %d blocks",
				maxTicketPoolHistoryDepth), http.StatusBadRequest)
			return
		}
	}

	if c.ticketPoolSem != nil {
		select {
		case c.ticketPoolSem <- struct{}{}:
			defer func() { <-c.ticketPoolSem }()
		default:
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
	}

	tp, err := c.DataSource.GetPool(idx)
	if err != nil {
		apiLog.Errorf("Unable to fetch ticket pool: %v", err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	if sortPool {
		sort.Strings(tp)
	}
	writeJSON(w, tp, m.GetIndentCtx(r))
}

func (c *appContext) getTicketPoolInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	tpi := c.DataSource.GetPoolInfo(ctx, int(idx))
	writeJSON(w, tpi, m.GetIndentCtx(r))
}

func (c *appContext) getTicketPoolInfoRange(w http.ResponseWriter, r *http.Request) {
	if useArray := r.URL.Query().Get("arrays"); useArray != "" {
		arrays, err := strconv.ParseBool(useArray)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		if arrays {
			c.getTicketPoolValAndSizeRange(w, r)
			return
		}
	}
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	if idx0 < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	idx := m.GetBlockIndexCtx(r)
	if idx < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	// Each TicketPoolInfo carries the block's winning tickets, so the object
	// form is limited like the block summary ranges. The compact arrays=true
	// form has no such limit.
	if idx >= idx0 && idx-idx0+1 > maxBlockRangeCount {
		http.Error(w, fmt.Sprintf("requested more than %d-block maximum", maxBlockRangeCount), http.StatusBadRequest)
		return
	}

	tpis := c.DataSource.GetPoolInfoRange(ctx, idx0, idx)
	if tpis == nil {
		http.Error(w, "invalid range", http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, tpis, m.GetIndentCtx(r))
}

func (c *appContext) getTicketPoolValAndSizeRange(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	if idx0 < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	idx := m.GetBlockIndexCtx(r)
	if idx < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	pvs, pss := c.DataSource.GetPoolValAndSizeRange(ctx, idx0, idx)
	if pvs == nil || pss == nil {
		http.Error(w, "invalid range", http.StatusUnprocessableEntity)
		return
	}

	tPVS := apitypes.TicketPoolValsAndSizes{
		StartHeight: uint32(idx0),
		EndHeight:   uint32(idx),
		Value:       pvs,
		Size:        pss,
	}
	writeJSON(w, tPVS, m.GetIndentCtx(r))
}

func (c *appContext) getStakeDiff(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx, err := c.getBlockHeightCtx(r)
	if err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	sdiff := c.DataSource.GetSDiff(ctx, int(idx))
	writeJSON(w, []float64{sdiff}, m.GetIndentCtx(r))
}

func (c *appContext) getStakeDiffRange(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	idx0 := m.GetBlockIndex0Ctx(r)
	if idx0 < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	idx := m.GetBlockIndexCtx(r)
	if idx < 0 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	sdiffs := c.DataSource.GetSDiffRange(ctx, idx0, idx)
	writeJSON(w, sdiffs, m.GetIndentCtx(r))
}

func (c *appContext) addressTotals(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	addresses, err := m.GetAddressCtx(r, c.Params)
	if err != nil || len(addresses) > 1 {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	address := addresses[0]
	totals, err := c.DataSource.AddressTotals(ctx, address)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("AddressTotals: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Warnf("failed to get address totals (%s): %v", address, err)
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, totals, m.GetIndentCtx(r))
}

// addressExists provides access to the existsaddresses RPC call and parses the
// hexadecimal string into a list of bools. A maximum of 64 addresses can be
// provided. Duplicates are not filtered.
func (c *appContext) addressExists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	addresses, err := m.GetAddressRawCtx(r, c.Params)
	if err != nil {
		apiLog.Errorf("addressExists rejecting request: %v", err)
		http.Error(w, "address parsing error", http.StatusBadRequest)
		return
	}
	// GetAddressCtx throws an error if there would be no addresses.
	strMask, err := c.nodeClient.ExistsAddresses(ctx, addresses)
	if err != nil {
		log.Warnf("existsaddress error: %v", err)
		http.Error(w, http.StatusText(422), 422)
		return
	}
	exists, err := existsMaskToBools(strMask, len(addresses))
	if err != nil {
		log.Warnf("existsaddress error: %v", err)
		http.Error(w, http.StatusText(422), 422)
		return
	}
	writeJSON(w, exists, m.GetIndentCtx(r))
}

// existsMaskToBools decodes the little-endian hexadecimal bit mask returned by
// the existsaddresses RPC into one bool per requested address. The mask may be
// at most 8 bytes, since it must fit in a uint64.
func existsMaskToBools(strMask string, numAddrs int) ([]bool, error) {
	b, err := hex.DecodeString(strMask)
	if err != nil {
		return nil, err
	}
	if len(b) > 8 {
		return nil, fmt.Errorf("existsaddresses mask is %d bytes, expected at most 8", len(b))
	}
	mask := binary.LittleEndian.Uint64(append(b, make([]byte, 8-len(b))...))
	exists := make([]bool, 0, numAddrs)
	for n := range numAddrs {
		exists = append(exists, (mask&(1<<uint8(n))) != 0)
	}
	return exists, nil
}

func (c *appContext) addressIoCsvNoCR(w http.ResponseWriter, r *http.Request) {
	c.addressIoCsv(false, w, r)
}
func (c *appContext) addressIoCsvCR(w http.ResponseWriter, r *http.Request) {
	c.addressIoCsv(true, w, r)
}

// Handler for address activity CSV file download.
// /download/address/io/{address}[/win]
func (c *appContext) addressIoCsv(crlf bool, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	wf, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "unable to flush streamed data", http.StatusBadRequest)
		return
	}

	addresses, err := m.GetAddressCtx(r, c.Params)
	if err != nil || len(addresses) > 1 {
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
		return
	}
	address := addresses[0]

	_, err = stdaddr.DecodeAddress(address, c.Params)
	if err != nil {
		log.Debugf("Error validating address %s: %v", address, err)
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	if c.csvSem != nil {
		select {
		case c.csvSem <- struct{}{}:
			defer func() { <-c.csvSem }()
		default:
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
	}

	// TODO: Improve the DB component also to avoid retrieving all row data
	// and/or put a hard limit on the number of rows that can be retrieved.
	// However it is a slice of pointers, and they are are also in the address
	// cache and thus shared across calls to the same address.
	rows, err := c.DataSource.AddressRowsCompact(ctx, address)
	if err != nil {
		log.Errorf("Failed to fetch AddressTxIoCsv: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	filename := fmt.Sprintf("address-io-%s-%d-%s.csv", address,
		c.Status.Height(), strconv.FormatInt(time.Now().Unix(), 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment;filename=%s", filename))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	writer := csv.NewWriter(w)
	writer.UseCRLF = crlf

	err = writer.Write([]string{"tx_hash", "direction", "io_index",
		"valid_mainchain", "value", "time_stamp", "tx_type", "matching_tx_hash"})
	if err != nil {
		return // too late to write an error code
	}
	writer.Flush()
	wf.Flush()

	// Rows are buffered by the csv.Writer and pushed to the client every
	// csvFlushRows rows rather than once per row, which would cost a write
	// syscall for each row of an address with a long history.
	const csvFlushRows = 1000
	var strValidMainchain, strDirection string
	for i, r := range rows {
		if r.ValidMainChain {
			strValidMainchain = "1"
		} else {
			strValidMainchain = "0"
		}
		if r.IsFunding {
			strDirection = "1"
		} else {
			strDirection = "-1"
		}

		var matchingTx string
		if r.MatchingTxHash != nil {
			matchingTx = r.MatchingTxHash.String()
		}

		err = writer.Write([]string{
			r.TxHash.String(),
			strDirection,
			strconv.FormatUint(uint64(r.TxVinVoutIndex), 10),
			strValidMainchain,
			strconv.FormatFloat(dcrutil.Amount(r.Value).ToCoin(), 'f', -1, 64),
			strconv.FormatInt(r.TxBlockTime, 10),
			txhelpers.TxTypeToString(int(r.TxType)),
			matchingTx,
		})
		if err != nil {
			return // too late to write an error code
		}
		if (i+1)%csvFlushRows == 0 {
			writer.Flush()
			wf.Flush()
		}
	}
	writer.Flush()
}

func (c *appContext) getAddressTxTypesData(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	addresses, err := m.GetAddressCtx(r, c.Params)
	if err != nil || len(addresses) > 1 {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	address := addresses[0]

	chartGrouping := m.GetChartGroupingCtx(r)
	if chartGrouping == "" {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}

	interval := dbtypes.TimeGroupingFromStr(chartGrouping)
	if interval == dbtypes.UnknownGrouping {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	data, err := c.DataSource.TxHistoryData(ctx, address, dbtypes.TxsType, interval)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("TxHistoryData: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Warnf("failed to get address (%s) history by tx type : %v", address, err)
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}

	writeJSON(w, data, m.GetIndentCtx(r))
}

func (c *appContext) getAddressTxAmountFlowData(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	addresses, err := m.GetAddressCtx(r, c.Params)
	if err != nil || len(addresses) > 1 {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	address := addresses[0]

	chartGrouping := m.GetChartGroupingCtx(r)
	if chartGrouping == "" {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	interval := dbtypes.TimeGroupingFromStr(chartGrouping)
	if interval == dbtypes.UnknownGrouping {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	data, err := c.DataSource.TxHistoryData(ctx, address, dbtypes.AmountFlow, interval)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("TxHistoryData: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Warnf("failed to get address (%s) history by amount flow: %v", address, err)
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}

	writeJSON(w, data, m.GetIndentCtx(r))
}

func (c *appContext) getTreasuryBalance(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	treasuryBalance, err := c.DataSource.TreasuryBalance(ctx)
	if err != nil {
		log.Errorf("TreasuryBalance failed: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	writeJSON(w, treasuryBalance, m.GetIndentCtx(r))
}

func (c *appContext) getTreasuryIO(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	chartGrouping := m.GetChartGroupingCtx(r)
	if chartGrouping == "" {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	interval := dbtypes.TimeGroupingFromStr(chartGrouping)
	if interval == dbtypes.UnknownGrouping {
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}
	data, err := c.DataSource.BinnedTreasuryIO(ctx, interval)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("BinnedTreasuryIO: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Warnf("failed to get treasury i/o: %v", err)
		http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
		return
	}

	writeJSON(w, data, m.GetIndentCtx(r))
}

// treasuryChartCache holds the precomputed combined-treasury balance series
// (decentralized account + legacy dev-fund address). The legacy address has a
// very large history, so its amount-flow query takes tens of seconds; building
// the series on demand would stall the request. Instead it is computed in the
// background and cached, then refreshed at most hourly.
type treasuryChartCache struct {
	sync.Mutex
	json     []byte
	at       time.Time
	updating bool
}

type balPoint struct {
	t int64
	v float64
}

// getTreasuryChart serves the combined treasury balance over time as
// {"t":[...],"balance":[...]} in DCR. It returns the cached series and kicks off
// a background refresh when the cache is empty or older than an hour. The first
// request after startup returns 503 while the series is built.
func (c *appContext) getTreasuryChart(w http.ResponseWriter, r *http.Request) {
	tc := c.treasuryChart
	tc.Lock()
	data := tc.json
	if (data == nil || time.Since(tc.at) > time.Hour) && !tc.updating {
		tc.updating = true
		go c.refreshTreasuryChart()
	}
	tc.Unlock()

	if data == nil {
		http.Error(w, "treasury chart is being prepared, try again shortly", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data) //nolint:errcheck
}

func (c *appContext) refreshTreasuryChart() {
	// This runs in its own goroutine, where a panic would crash the whole
	// process (net/http only recovers handler panics). Contain it and clear
	// the updating flag so a later request can retry the build.
	defer func() {
		if p := recover(); p != nil {
			apiLog.Errorf("refreshTreasuryChart panic: %v", p)
			c.treasuryChart.Lock()
			c.treasuryChart.updating = false
			c.treasuryChart.Unlock()
		}
	}()
	data, err := c.buildTreasuryChart(context.Background())
	c.treasuryChart.Lock()
	defer c.treasuryChart.Unlock()
	c.treasuryChart.updating = false
	if err != nil {
		apiLog.Errorf("buildTreasuryChart failed: %v", err)
		return
	}
	c.treasuryChart.json = data
	c.treasuryChart.at = time.Now()
}

// buildTreasuryChart computes the combined (decentralized + legacy) treasury
// balance over time at monthly resolution. The decentralized account jumps when
// the legacy treasury was migrated into it (early 2022); adding the legacy
// balance, which falls by the same amount, yields a smooth total.
func (c *appContext) buildTreasuryChart(ctx context.Context) ([]byte, error) {
	devAddr, err := dbtypes.DevSubsidyAddress(c.Params)
	if err != nil {
		return nil, fmt.Errorf("DevSubsidyAddress: %w", err)
	}
	legacy, err := c.DataSource.TxHistoryData(ctx, devAddr, dbtypes.AmountFlow, dbtypes.MonthGrouping)
	if err != nil {
		return nil, fmt.Errorf("legacy TxHistoryData: %w", err)
	}
	dec, err := c.DataSource.BinnedTreasuryIO(ctx, dbtypes.MonthGrouping)
	if err != nil {
		return nil, fmt.Errorf("BinnedTreasuryIO: %w", err)
	}

	legacyBal := cumulativeBalance(legacy)
	decBal := cumulativeBalance(dec)
	if len(legacyBal) == 0 && len(decBal) == 0 {
		return nil, fmt.Errorf("no treasury data")
	}

	// Merge the two running-balance series onto the sorted union of their
	// timestamps, carrying each series' last known balance forward (an as-of
	// join), and sum.
	times := mergeBalanceTimes(legacyBal, decBal)
	out := struct {
		T       []int64   `json:"t"`
		Balance []float64 `json:"balance"`
	}{
		T:       make([]int64, len(times)),
		Balance: make([]float64, len(times)),
	}
	var li, di int
	var lv, dv float64
	for i, t := range times {
		for li < len(legacyBal) && legacyBal[li].t <= t {
			lv = legacyBal[li].v
			li++
		}
		for di < len(decBal) && decBal[di].t <= t {
			dv = decBal[di].v
			di++
		}
		out.T[i] = t
		out.Balance[i] = lv + dv
	}
	return json.Marshal(out)
}

// cumulativeBalance turns a received/sent time series (DCR) into a running
// balance, ordered by time. Subtracting in float space avoids the unsigned
// underflow that received-sent would hit in spend-heavy periods.
func cumulativeBalance(cd *dbtypes.ChartsData) []balPoint {
	if cd == nil {
		return nil
	}
	n := len(cd.Time)
	if len(cd.Received) < n {
		n = len(cd.Received)
	}
	if len(cd.Sent) < n {
		n = len(cd.Sent)
	}
	pts := make([]balPoint, 0, n)
	var bal float64
	for i := 0; i < n; i++ {
		bal += cd.Received[i] - cd.Sent[i]
		pts = append(pts, balPoint{t: cd.Time[i].UNIX(), v: bal})
	}
	return pts
}

// mergeBalanceTimes returns the sorted union of two balance series' timestamps.
func mergeBalanceTimes(a, b []balPoint) []int64 {
	seen := make(map[int64]struct{}, len(a)+len(b))
	for _, p := range a {
		seen[p.t] = struct{}{}
	}
	for _, p := range b {
		seen[p.t] = struct{}{}
	}
	times := make([]int64, 0, len(seen))
	for t := range seen {
		times = append(times, t)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	return times
}

func (c *appContext) ChartTypeData(w http.ResponseWriter, r *http.Request) {
	chartType := m.GetChartTypeCtx(r)
	bin := r.URL.Query().Get("bin")
	// Support the deprecated URL parameter "zoom".
	if bin == "" {
		bin = r.URL.Query().Get("zoom")
	}
	axis := r.URL.Query().Get("axis")
	chartData, err := c.charts.Chart(chartType, bin, axis)
	if err != nil {
		http.NotFound(w, r)
		log.Warnf(`Error fetching chart %q at bin level '%s': %v`, chartType, bin, err)
		return
	}
	// Optional ?max=N downsamples the series server-side so preview/overview
	// charts don't ship full history (which is large and slow to transfer). The
	// detail view omits max to keep full resolution for its range presets.
	// Skip downsampling on bin=block (multi-MB per-block JSON arrays) and snap
	// max to coarse presets cached per block height to prevent CPU/memory DoS.
	if maxStr := r.URL.Query().Get("max"); maxStr != "" && bin != "block" {
		if maxPoints, perr := strconv.Atoi(maxStr); perr == nil && maxPoints >= 2 {
			snapped := snapChartMaxPoints(maxPoints)
			var height uint32
			if c.Status != nil {
				height = c.Status.Height()
			}
			key := downsampleCacheKey{
				chartType: chartType,
				bin:       bin,
				axis:      axis,
				maxPoints: snapped,
			}
			if cached, ok := c.downsampleCache.get(height, key); ok {
				chartData = cached
			} else if ds, derr := downsampleChartJSON(chartData, snapped); derr == nil {
				c.downsampleCache.set(height, key, ds)
				chartData = ds
			}
		}
	}
	// These series change at most once per block; let browsers (and a CDN, if
	// configured to cache /api) reuse the response briefly to ease the load of
	// the many-chart overview page.
	w.Header().Set("Cache-Control", "public, max-age=120")
	writeJSONBytes(w, chartData)
}

// downsampleChartJSON reduces every equal-length numeric array in a chart
// response (e.g. t, supply, rate) to at most maxPoints, keeping the arrays
// aligned: the x array ("t" or "h") keeps each bucket's first (integer) value
// while y arrays are averaged per bucket. Scalar metadata fields (bin, axis,
// window, offset) are left untouched and a "downsampled":true marker is added.
// The input is returned unchanged if it can't be parsed, already fits, or has
// no explicit x array — in index-implicit responses (bin=block or window
// binning, where height is a function of the array index), dropping elements
// would silently remap every point to a wrong height.
func downsampleChartJSON(data []byte, maxPoints int) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return data, nil //nolint:nilerr // unparseable input is served as-is, as documented above
	}
	// Index-implicit responses are served unchanged, so skip decoding their
	// (possibly per-block) numeric arrays.
	isArray := func(k string) bool {
		raw := obj[k]
		return len(raw) > 0 && raw[0] == '['
	}
	if !isArray("t") && !isArray("h") {
		return data, nil
	}
	arrays := make(map[string][]float64)
	seriesLen := 0
	for k, raw := range obj {
		if len(raw) == 0 || raw[0] != '[' {
			continue // scalar metadata, not an array
		}
		var vals []float64
		if err := json.Unmarshal(raw, &vals); err != nil || len(vals) == 0 {
			continue
		}
		arrays[k] = vals
		if len(vals) > seriesLen {
			seriesLen = len(vals)
		}
	}
	if seriesLen <= maxPoints || len(arrays) == 0 {
		return data, nil
	}
	axisKey := ""
	for _, k := range []string{"t", "h"} {
		if len(arrays[k]) == seriesLen {
			axisKey = k
			break
		}
	}
	if axisKey == "" {
		return data, nil // index-implicit x axis: serve full resolution
	}
	for k, vals := range arrays {
		if len(vals) != seriesLen {
			continue // keep any out-of-step aux array as-is to avoid misalignment
		}
		var out []float64
		if k == axisKey {
			// Keep original (integer) timestamps/heights: each bucket is
			// anchored at its first sample rather than a fractional mean.
			out = bucketFirst(vals, maxPoints)
		} else {
			out = bucketAverage(vals, maxPoints)
		}
		b, err := json.Marshal(out)
		if err != nil {
			return data, nil //nolint:nilerr // fall back to full resolution rather than fail the request
		}
		obj[k] = b
	}
	// Averaged buckets no longer sum to the full-resolution totals while "bin"
	// still names the original bin width; flag the response so consumers that
	// accumulate or sum can tell it apart from full-resolution data.
	obj["downsampled"] = json.RawMessage("true")
	return json.Marshal(obj)
}

// bucketFirst reduces vals to target points by taking the first value of each
// equal-width bucket.
func bucketFirst(vals []float64, target int) []float64 {
	n := len(vals)
	if target <= 0 || n <= target {
		return vals
	}
	out := make([]float64, target)
	for i := range out {
		out[i] = vals[i*n/target]
	}
	return out
}

// bucketAverage reduces vals to target points by averaging equal-width buckets.
func bucketAverage(vals []float64, target int) []float64 {
	n := len(vals)
	if target <= 0 || n <= target {
		return vals
	}
	out := make([]float64, target)
	for i := 0; i < target; i++ {
		start := i * n / target
		end := (i + 1) * n / target
		if end <= start {
			end = start + 1
		}
		var sum float64
		for j := start; j < end; j++ {
			sum += vals[j]
		}
		out[i] = sum / float64(end-start)
	}
	return out
}

// route: /market/{token}/candlestick/{bin}
func (c *appContext) getCandlestickChart(w http.ResponseWriter, r *http.Request) {
	if c.xcBot == nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	token := m.RetrieveExchangeTokenCtx(r)
	bin := m.RetrieveStickWidthCtx(r)
	currencyPair, err := c.retrieveCurrencyPair(r)
	if token == "" || bin == "" || err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	chart, err := c.xcBot.QuickSticks(token, currencyPair, bin)
	if err != nil {
		apiLog.Infof("QuickSticks error: %v", err)
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
		return
	}
	writeJSONBytes(w, chart)
}

// route: /market/{token}/depth
func (c *appContext) getDepthChart(w http.ResponseWriter, r *http.Request) {
	if c.xcBot == nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	token := m.RetrieveExchangeTokenCtx(r)
	currencyPair, err := c.retrieveCurrencyPair(r)
	if token == "" || err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	chart, err := c.xcBot.QuickDepth(token, currencyPair)
	if err != nil {
		apiLog.Infof("QuickDepth error: %v", err)
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
		return
	}
	writeJSONBytes(w, chart)
}

func (c *appContext) getAddressTransactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	addresses, err := m.GetAddressCtx(r, c.Params)
	if err != nil || len(addresses) > 1 {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	address := addresses[0]

	count := int64(m.GetNCtx(r))
	skip := int64(m.GetMCtx(r))
	if count <= 0 {
		count = 10
	} else if count > 8000 {
		count = 8000
	}
	if skip <= 0 {
		skip = 0
	}

	txs, err := c.DataSource.AddressTransactionDetails(ctx, address, count, skip, dbtypes.AddrTxnAll)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("AddressTransactionDetails: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}

	if txs == nil || err != nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	writeJSON(w, txs, m.GetIndentCtx(r))
}

// getAddressTransactionsRaw handles the various /address/{addr}/.../raw API
// endpoints.
func (c *appContext) getAddressTransactionsRaw(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	addresses, err := m.GetAddressCtx(r, c.Params)
	if err != nil || len(addresses) > 1 {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	address := addresses[0]

	count := int64(m.GetNCtx(r))
	skip := int64(m.GetMCtx(r))
	if count <= 0 {
		count = 10
	} else if count > 1000 {
		count = 1000
	}
	if skip <= 0 {
		skip = 0
	}

	txs := c.DataSource.GetAddressTransactionsRawWithSkip(ctx, address, int(count), int(skip))
	if txs == nil {
		http.Error(w, http.StatusText(422), 422)
		return
	}

	writeJSON(w, txs, m.GetIndentCtx(r))
}

// getAgendaData processes a request for agenda chart data from /agenda/{agendaId}.
func (c *appContext) getAgendaData(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	agendaID := m.GetAgendaIdCtx(r)
	if agendaID == "" {
		http.Error(w, http.StatusText(422), 422)
		return
	}
	chartDataByTime, err := c.DataSource.AgendaVotes(ctx, agendaID, 0)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("AgendaVotes timeout error %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}

	chartDataByHeight, err := c.DataSource.AgendaVotes(ctx, agendaID, 1)
	if dbtypes.IsTimeoutErr(err) {
		apiLog.Errorf("AgendaVotes timeout error: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}

	data := &apitypes.AgendaAPIResponse{
		ByHeight: chartDataByHeight,
		ByTime:   chartDataByTime,
	}

	writeJSON(w, data, "")
}

func (c *appContext) getExchanges(w http.ResponseWriter, r *http.Request) {
	if c.xcBot == nil {
		http.Error(w, "Exchange monitoring disabled.", http.StatusServiceUnavailable)
		return
	}
	// Don't provide any info if the bot is in the failed state.
	if c.xcBot.IsFailed() {
		http.Error(w, "No exchange data available", http.StatusNotFound)
		return
	}

	code := r.URL.Query().Get("code")
	var state *exchanges.ExchangeBotState
	if code != "" && code != c.xcBot.Index {
		var err error
		state, err = c.xcBot.ConvertedState(code)
		if err != nil {
			http.Error(w, fmt.Sprintf("No exchange data for code %q", html.EscapeString(code)), http.StatusNotFound)
			return
		}
	} else {
		state = c.xcBot.State()
	}
	writeJSON(w, state, m.GetIndentCtx(r))
}

func (c *appContext) getExchangeRates(w http.ResponseWriter, r *http.Request) {
	if c.xcBot == nil {
		http.Error(w, "Exchange rate monitoring disabled.", http.StatusServiceUnavailable)
		return
	}
	// Don't provide any info if the bot is in the failed state.
	if c.xcBot.IsFailed() {
		http.Error(w, "No exchange rate data available", http.StatusNotFound)
		return
	}

	code := r.URL.Query().Get("code")
	var rates *exchanges.ExchangeRates
	if code != "" && code != c.xcBot.Index {
		var err error
		rates, err = c.xcBot.ConvertedRates(code)
		if err != nil {
			http.Error(w, fmt.Sprintf("No exchange rate data for code %q", html.EscapeString(code)), http.StatusNotFound)
			return
		}
	} else {
		rates = c.xcBot.Rates()
	}

	writeJSON(w, rates, m.GetIndentCtx(r))
}

func (c *appContext) getCurrencyCodes(w http.ResponseWriter, r *http.Request) {
	if c.xcBot == nil {
		http.Error(w, "Exchange monitoring disabled.", http.StatusServiceUnavailable)
		return
	}

	codes := c.xcBot.AvailableIndices()
	if len(codes) == 0 {
		http.Error(w, "No codes found.", http.StatusNotFound)
		return
	}
	writeJSON(w, codes, m.GetIndentCtx(r))
}

// getAgendasData returns high level agendas details that includes Name,
// Description, Vote Version, VotingDone height, Activated, HardForked,
// StartTime and ExpireTime.
func (c *appContext) getAgendasData(w http.ResponseWriter, _ *http.Request) {
	agendas, err := c.AgendaDB.AllAgendas()
	if err != nil {
		apiLog.Errorf("agendadb AllAgendas error: %v", err)
		http.Error(w, "agendadb.AllAgendas failed.", http.StatusServiceUnavailable)
		return
	}

	voteMilestones, err := c.DataSource.AllAgendas()
	if err != nil {
		apiLog.Errorf("AllAgendas timeout error: %v", err)
		http.Error(w, "Database timeout.", http.StatusServiceUnavailable)
		return
	}

	data := make([]apitypes.AgendasInfo, 0, len(agendas))
	for index := range agendas {
		val := agendas[index]
		agendaMilestone := voteMilestones[val.ID]
		agendaMilestone.StartTime = time.Unix(int64(val.StartTime), 0).UTC()
		agendaMilestone.ExpireTime = time.Unix(int64(val.ExpireTime), 0).UTC()

		data = append(data, apitypes.AgendasInfo{
			Name:        val.ID,
			Description: val.Description,
			VoteVersion: val.VoteVersion,
			MileStone:   &agendaMilestone,
			Mask:        val.Mask,
		})
	}
	writeJSON(w, data, "")
}

func (c *appContext) StakeVersionLatestCtx(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := m.StakeVersionLatestCtx(r, c.DataSource.GetStakeVersionsLatest)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (c *appContext) BlockHashPathAndIndexCtx(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := m.BlockHashPathAndIndexCtx(r, c.DataSource)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (c *appContext) BlockIndexLatestCtx(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := m.BlockIndexLatestCtx(r, c.DataSource)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (c *appContext) getBlockHeightCtx(r *http.Request) (int64, error) {
	return m.GetBlockHeightCtx(r, c.DataSource)
}

func (c *appContext) getBlockHashCtx(r *http.Request) (string, error) {
	ctx := r.Context()

	hash, err := m.GetBlockHashCtx(r)
	if err != nil {
		idx := int64(m.GetBlockIndexCtx(r))
		hash, err = c.DataSource.GetBlockHash(ctx, idx)
		if err != nil {
			apiLog.Errorf("Unable to GetBlockHash: %v", err)
			return "", err
		}
	}
	return hash, nil
}

// retrieveCurrencyPair tries to fetch the currency pair from the request query.
func (c *appContext) retrieveCurrencyPair(r *http.Request) (exchanges.CurrencyPair, error) {
	pair := exchanges.CurrencyPair(r.URL.Query().Get("currencyPair"))
	if pair == "" {
		// Use the DCR-BTC pair for backward compatibility.
		pair = exchanges.CurrencyPairDCRBTC
	}
	if !pair.IsValidDCRPair() {
		return "", fmt.Errorf("invalid currency pair (%s)", pair)
	}
	return pair, nil
}
