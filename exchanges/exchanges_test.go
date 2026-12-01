// Copyright (c) 2019-2021, The Decred developers
// See LICENSE for details.

package exchanges

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dexcandles "decred.org/dcrdex/dex/candles"
	"decred.org/dcrdex/dex/msgjson"
	"github.com/decred/slog"
)

func enableTestLog() {
	if log == slog.Disabled {
		UseLogger(slog.NewBackend(os.Stdout).Logger("EXE"))
		log.SetLevel(slog.LevelTrace)
	}
}

// Satisfies the websocketFeed interface
type dexWS struct {
	r        chan []byte
	readDone chan struct{}
	done     chan struct{}
	closed   uint32
	candleID chan uint64
}

func newDexWS() *dexWS {
	return &dexWS{
		r:        make(chan []byte),
		readDone: make(chan struct{}),
		done:     make(chan struct{}),
		candleID: make(chan uint64, 1),
	}
}

func (ws *dexWS) Done() chan struct{} {
	return ws.done
}

func (ws *dexWS) Read() ([]byte, error) {
	b, ok := <-ws.r
	if !ok {
		return nil, fmt.Errorf("closed (expected)")
	}
	return b, nil
}

func (ws *dexWS) Write(thing interface{}) error {
	msg, ok := thing.(*msgjson.Message)
	if !ok {
		panic("sent a non message")
	}
	switch msg.Route {
	case msgjson.CandlesRoute:
		ws.candleID <- msg.ID
	}
	return nil
}

func (ws *dexWS) Close() {
	if !atomic.CompareAndSwapUint32(&ws.closed, 0, 1) {
		return
	}
	close(ws.done)
	close(ws.r)
}

func (ws *dexWS) On() bool {
	select {
	case <-ws.done:
		return false
	default:
	}
	return true
}

func newTestDex() *DecredDEX {
	return &DecredDEX{
		CommonExchange: &CommonExchange{
			token: DexDotDecred,
			currentState: map[CurrencyPair]*ExchangeState{
				CurrencyPairDCRBTC: {
					BaseState: BaseState{Price: 1},
				},
			},
			channels: &BotChannels{
				exchange: make(chan *ExchangeUpdate, 2),
			},
			asks: make(wsOrders),
			buys: make(wsOrders),
		},
		ords:         make(map[string]*msgjson.BookOrderNote),
		candleCaches: make(map[uint64]*candleCache),
		reqs:         make(map[uint64]func(*msgjson.Message)),
	}
}

func TestDecredDEX(t *testing.T) {
	enableTestLog()

	dcr := newTestDex()
	ws := newDexWS()
	dcr.ws = ws

	mktID := "dcr_btc"

	var oidCounter int
	newOID := func() []byte {
		oidCounter++
		return []byte(strconv.Itoa(oidCounter))
	}
	var seqCounter uint64
	nextSeq := func() uint64 {
		seqCounter++
		return seqCounter
	}

	bookOrderNote := func(side uint8, qty, rate, seq uint64) *msgjson.BookOrderNote {
		return &msgjson.BookOrderNote{
			OrderNote: msgjson.OrderNote{
				Seq:      seq,
				MarketID: mktID,
				OrderID:  newOID(),
			},
			TradeNote: msgjson.TradeNote{
				Side:     side,
				Quantity: qty,
				Rate:     rate,
			},
		}
	}

	subID, _ := dcr.request(msgjson.OrderBookRoute, nil, dcr.handleSubResponse)

	seq := nextSeq()

	initialOrderBook, _ := msgjson.NewResponse(subID, &msgjson.OrderBook{
		MarketID: mktID,
		Seq:      nextSeq(),
		Orders: []*msgjson.BookOrderNote{
			bookOrderNote(msgjson.BuyOrderNum, 2, 11, seq), // oid 1
			bookOrderNote(msgjson.BuyOrderNum, 3, 12, seq), // oid 2
			bookOrderNote(msgjson.BuyOrderNum, 4, 13, seq), // oid 3
			// mid gap = 14
			bookOrderNote(msgjson.SellOrderNum, 4, 15, seq), // oid 4
			bookOrderNote(msgjson.SellOrderNum, 3, 16, seq), // oid 5
			bookOrderNote(msgjson.SellOrderNum, 2, 17, seq), // oid 6
		},
	}, nil)

	newBookOrderMsg := func(side uint8, qty, rate uint64) *msgjson.Message {
		msg, _ := msgjson.NewNotification(msgjson.BookOrderRoute, bookOrderNote(side, qty, rate, nextSeq()))
		return msg
	}

	newUnbookOrderMsg := func(oid []byte) *msgjson.Message {
		msg, _ := msgjson.NewNotification(msgjson.UnbookOrderRoute, &msgjson.UnbookOrderNote{
			Seq:      nextSeq(),
			MarketID: mktID,
			OrderID:  oid,
		})
		return msg
	}

	newUpdateRemainingMsg := func(oid []byte, remaining uint64) *msgjson.Message {
		msg, _ := msgjson.NewNotification(msgjson.UpdateRemainingRoute, &msgjson.UpdateRemainingNote{
			OrderNote: msgjson.OrderNote{
				Seq:      nextSeq(),
				MarketID: mktID,
				OrderID:  oid,
			},
			Remaining: remaining,
		})
		return msg
	}

	checkLengths := func(askLen, buyLen int) {
		t.Helper()
		time.Sleep(10 * time.Millisecond)
		dcr.orderMtx.RLock()
		defer dcr.orderMtx.RUnlock()
		if len(dcr.asks) != askLen || len(dcr.buys) != buyLen {
			t.Errorf("unexpected order book lengths (%d, %d). expected (%d, %d)",
				len(dcr.asks), len(dcr.buys), askLen, buyLen)
		}
	}

	dcr.wsProcessor = dcr.processWsMessage
	dcr.buys = make(wsOrders)
	dcr.asks = make(wsOrders)
	dcr.currentState = map[CurrencyPair]*ExchangeState{
		CurrencyPairDCRBTC: {BaseState: BaseState{Price: 1}},
	}
	dcr.startWebsocket()
	defer dcr.ws.Close()

	ws.r <- mustEncode(initialOrderBook)
	checkLengths(3, 3)

	ws.r <- mustEncode(newBookOrderMsg(msgjson.BuyOrderNum, 1, 10))
	checkLengths(3, 4)

	ws.r <- mustEncode(newUnbookOrderMsg([]byte(strconv.Itoa(oidCounter))))
	checkLengths(3, 3)

	ws.r <- mustEncode(newUpdateRemainingMsg([]byte("3"), 1))
	checkLengths(3, 3)
	depths := dcr.wsDepths()
	bestBuy := depths.Bids[0]
	if eightPtKey(bestBuy.Quantity) != 1 {
		t.Fatalf("wrong quantity after update_remaining: wanted 0.00000001, got %.8f", bestBuy.Quantity)
	}
	if eightPtKey(depths.MidGap()) != 14 {
		t.Fatalf("mid-gap wrong. wanted 0.00000014, got %.8f", depths.MidGap())
	}

	// Send through a config response to trigger the candles request.
	msg, _ := msgjson.NewResponse(2, &msgjson.ConfigResult{BinSizes: []string{"24h"}}, nil)
	dcr.handleConfigResponse(msg)

	// Get the ID of the request, and prepare a response.
	var candleID uint64
	select {
	case candleID = <-ws.candleID:
	case <-time.After(time.Second):
		t.Fatalf("no candles request received")
	}

	msg, _ = msgjson.NewResponse(candleID, &msgjson.WireCandles{
		StartStamps:  []uint64{1000},
		EndStamps:    []uint64{87400000},
		MatchVolumes: []uint64{1},
		QuoteVolumes: []uint64{2},
		HighRates:    []uint64{3},
		LowRates:     []uint64{4},
		StartRates:   []uint64{5},
		EndRates:     []uint64{6},
	}, nil)

	ws.r <- mustEncode(msg)

	// Just make sure that a cache was created and stored.
	tStart := time.Now()
	var numCaches int
	for {
		if time.Since(tStart) > 100*time.Millisecond {
			t.Fatalf("candles never received")
		}
		dcr.cacheMtx.RLock()
		numCaches = len(dcr.candleCaches)
		dcr.cacheMtx.RUnlock()
		if numCaches > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
}

func mustEncode(thing interface{}) []byte {
	b, err := json.Marshal(thing)
	if err != nil {
		panic(fmt.Sprintf("Marshal error encoding thing of type %T: %v", thing, err))
	}
	return b
}

func TestConvertedState(t *testing.T) {
	bot, err := NewExchangeBot(&ExchangeBotConfig{Index: "USD"})
	if err != nil {
		t.Fatalf("NewExchangeBot error: %v", err)
	}
	defer func() {
		for _, ch := range bot.quitChans {
			close(ch)
		}
	}()

	if b := bot.StateBytes(); len(b) != 0 {
		t.Fatalf("expected empty StateBytes before any update, got %d bytes", len(b))
	}

	xcState := &ExchangeState{BaseState: BaseState{Price: 0.0005, Volume: 1000}}
	// SilentUpdate records the exchange's update time, which the bot requires
	// for the exchange's data to count toward the price.
	bot.Exchanges[Binance].SilentUpdate(CurrencyPairDCRBTC, xcState)
	err = bot.updateIndices(&IndexUpdate{
		Token:        Coinbase,
		CurrencyPair: BTCIndex,
		Indices:      FiatIndices{"USD": 60000, "EUR": 50000},
	})
	if err != nil {
		t.Fatalf("updateIndices error: %v", err)
	}
	err = bot.updateExchange(&ExchangeUpdate{
		Token:        Binance,
		CurrencyPair: CurrencyPairDCRBTC,
		State:        xcState,
	})
	if err != nil {
		t.Fatalf("updateExchange error: %v", err)
	}
	if bot.IsFailed() {
		t.Fatalf("bot failed after valid updates")
	}

	state, err := bot.ConvertedState("EUR")
	if err != nil {
		t.Fatalf("ConvertedState error: %v", err)
	}
	if state.BtcPrice != 50000 {
		t.Errorf("wrong converted BTC price: wanted 50000, got %f", state.BtcPrice)
	}
	if state.Price != 25 {
		t.Errorf("wrong converted DCR price: wanted 25, got %f", state.Price)
	}

	// A request for an unavailable currency is an error for that request
	// only. It must not put the bot into the failed state.
	if _, err = bot.ConvertedState("XYZ"); err == nil {
		t.Errorf("no error for unavailable currency")
	}
	if _, err = bot.ConvertedRates("XYZ"); err == nil {
		t.Errorf("no error for unavailable currency")
	}
	if bot.IsFailed() {
		t.Errorf("bot failed after a conversion request for an unavailable currency")
	}

	b := bot.StateBytes()
	var decoded ExchangeBotState
	if err = json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("error decoding StateBytes: %v", err)
	}
	if decoded.Price != 30 || decoded.BtcPrice != 60000 {
		t.Errorf("wrong prices in StateBytes: %f, %f", decoded.Price, decoded.BtcPrice)
	}
	// Cached until the next update.
	if b2 := bot.StateBytes(); &b2[0] != &b[0] {
		t.Errorf("StateBytes re-encoded an unchanged state")
	}
	err = bot.updateIndices(&IndexUpdate{
		Token:        Coinbase,
		CurrencyPair: BTCIndex,
		Indices:      FiatIndices{"USD": 70000},
	})
	if err != nil {
		t.Fatalf("updateIndices error: %v", err)
	}
	if err = json.Unmarshal(bot.StateBytes(), &decoded); err != nil {
		t.Fatalf("error decoding StateBytes: %v", err)
	}
	if decoded.BtcPrice != 70000 {
		t.Errorf("StateBytes not updated: BTC price %f", decoded.BtcPrice)
	}
}

func TestDecredDEXHandleCandlesMismatchedLengths(t *testing.T) {
	enableTestLog()
	dcr := newTestDex()
	msg, err := msgjson.NewResponse(1, &msgjson.WireCandles{
		StartStamps:  []uint64{1000, 2000},
		EndStamps:    []uint64{87400000},
		MatchVolumes: []uint64{1},
		QuoteVolumes: []uint64{2},
		HighRates:    []uint64{},
		LowRates:     []uint64{4},
		StartRates:   []uint64{5},
		EndRates:     []uint64{6},
	}, nil)
	if err != nil {
		t.Fatalf("NewResponse error: %v", err)
	}

	// Must reject malformed WireCandles without panicking or storing a cache.
	dcr.handleCandles(candlestickKey("1d"), msg)
	if len(dcr.candles()) != 0 {
		t.Fatalf("expected no candle cache stored for malformed response, got %d", len(dcr.candles()))
	}
}

func TestExchangeBotRejectsNonFiniteAndNegative(t *testing.T) {
	bot, err := NewExchangeBot(&ExchangeBotConfig{Index: "USD"})
	if err != nil {
		t.Fatalf("NewExchangeBot error: %v", err)
	}
	defer func() {
		for _, ch := range bot.quitChans {
			close(ch)
		}
	}()

	// Seed valid baseline state.
	validState := &ExchangeState{BaseState: BaseState{Price: 0.0005, Volume: 1000}}
	bot.Exchanges[Binance].SilentUpdate(CurrencyPairDCRBTC, validState)
	if err = bot.updateIndices(&IndexUpdate{
		Token:        Coinbase,
		CurrencyPair: BTCIndex,
		Indices:      FiatIndices{"USD": 60000, "BAD_INF": math.Inf(1), "BAD_NAN": math.NaN(), "BAD_NEG": -5},
	}); err != nil {
		t.Fatalf("updateIndices valid baseline error: %v", err)
	}
	if err = bot.updateExchange(&ExchangeUpdate{
		Token:        Binance,
		CurrencyPair: CurrencyPairDCRBTC,
		State:        validState,
	}); err != nil {
		t.Fatalf("updateExchange valid baseline error: %v", err)
	}

	// Non-finite or negative exchange updates must be rejected and must not
	// poison the bot price or break JSON serialization.
	badStates := []*ExchangeState{
		{BaseState: BaseState{Price: math.NaN(), Volume: 100}},
		{BaseState: BaseState{Price: math.Inf(1), Volume: 100}},
		{BaseState: BaseState{Price: -1, Volume: 100}},
		{BaseState: BaseState{Price: 0.0005, Volume: math.NaN()}},
		{BaseState: BaseState{Price: 0.0005, Volume: -10}},
		{BaseState: BaseState{Price: 0.0005, Volume: 100, Change: math.NaN()}},
	}
	for i, bad := range badStates {
		if err = bot.updateExchange(&ExchangeUpdate{
			Token:        Binance,
			CurrencyPair: CurrencyPairDCRBTC,
			State:        bad,
		}); err == nil {
			t.Errorf("case %d: expected error for invalid exchange state %+v, got nil", i, bad.BaseState)
		}
	}

	if got := bot.Price(); math.IsNaN(got) || math.IsInf(got, 0) || got != 30 {
		t.Fatalf("bot price poisoned: got %v, want 30", got)
	}
	if b := bot.StateBytes(); len(b) == 0 {
		t.Fatalf("StateBytes empty/broken after rejected non-finite updates")
	}
	if _, err = bot.ConvertedState("BAD_INF"); err == nil {
		t.Errorf("expected error for Inf index rate BAD_INF")
	}
	if _, err = bot.ConvertedState("BAD_NAN"); err == nil {
		t.Errorf("expected error for NaN index rate BAD_NAN")
	}
	if _, err = bot.ConvertedState("BAD_NEG"); err == nil {
		t.Errorf("expected error for negative index rate BAD_NEG")
	}
}

func TestDecredDEXRefreshRaceAndStartWebsocketNil(t *testing.T) {
	enableTestLog()

	// 1. startWebsocket with nil ws must not panic.
	dcr := newTestDex()
	dcr.startWebsocket()
	time.Sleep(5 * time.Millisecond)

	// 2. Concurrent EpochReportRoute processing and Refresh must be race-free
	// on candleCache.Delta and dcr.lastRate.
	dcr.ws = newDexWS()
	dcr.wsInitialized()
	dcr.wsUpdated()
	binSize := uint64(candlestickKey("1d").duration().Milliseconds())
	cache := &candleCache{
		Cache:     dexcandles.NewCache(2, binSize),
		key:       candlestickKey("1d"),
		lastStamp: 86400000,
	}
	cache.Add(&msgjson.Candle{
		StartStamp:  1000,
		EndStamp:    86400000,
		EndRate:     50000,
		HighRate:    50000,
		LowRate:     50000,
		StartRate:   50000,
		MatchVolume: 100000000,
	})
	dcr.setCandleCache(binSize, cache)
	dcr.setRate(0.0005)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := uint64(1); i <= 50; i++ {
			note := &msgjson.EpochReportNote{
				Candle: msgjson.Candle{
					StartStamp:  i * 86400000,
					EndStamp:    (i + 1) * 86400000,
					EndRate:     50000 + i,
					HighRate:    50000 + i,
					LowRate:     50000,
					StartRate:   50000,
					MatchVolume: 100000000,
				},
			}
			msg, err := msgjson.NewNotification(msgjson.EpochReportRoute, note)
			if err == nil {
				dcr.processWsMessage(mustEncode(msg))
			}
		}
	}()

	for i := 0; i < 50; i++ {
		dcr.Refresh()
		select {
		case <-dcr.channels.exchange:
		default:
		}
	}
	<-done
}

func TestBinanceDepthResponseUpdateIDTag(t *testing.T) {
	var resp BinanceDepthResponse
	if err := json.Unmarshal([]byte(`{"lastUpdateId":12345,"bids":[],"asks":[]}`), &resp); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if resp.UpdateID != 12345 {
		t.Fatalf("expected UpdateID 12345, got %d", resp.UpdateID)
	}
}

func TestExchangeBotRatesNilStateNoPanic(t *testing.T) {
	bot := &ExchangeBot{}
	if got := bot.Rates(); got != nil {
		t.Fatalf("expected nil Rates() before first update, got %+v", got)
	}
}

func TestQuickSticksAndQuickDepthConcurrent(t *testing.T) {
	enableTestLog()
	bot := &ExchangeBot{
		Index:           "USD",
		config:          &ExchangeBotConfig{},
		RequestExpiry:   time.Hour,
		versionedCharts: make(map[string]*versionedChart),
		chartVersions:   make(map[string]int),
		currentState: ExchangeBotState{
			Price: 25.0,
			DCRExchanges: map[string]map[CurrencyPair]*ExchangeState{
				Binance: {
					CurrencyPairDCRBTC: {
						Candlesticks: map[candlestickKey]Candlesticks{
							candlestickKey("1d"): {{Start: time.Unix(1_700_000_000, 0), Close: 0.0005}},
						},
						Depth: &DepthData{
							Time: 1_700_000_000,
							Bids: []DepthPoint{{Quantity: 10, Price: 0.0005}},
						},
					},
				},
			},
		},
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			b, err := bot.QuickSticks(Binance, CurrencyPairDCRBTC, "1d")
			if err != nil || len(b) == 0 {
				t.Errorf("QuickSticks failed: err=%v len=%d", err, len(b))
			}
		}()
		go func() {
			defer wg.Done()
			b, err := bot.QuickDepth(Binance, CurrencyPairDCRBTC)
			if err != nil || len(b) == 0 {
				t.Errorf("QuickDepth failed: err=%v len=%d", err, len(b))
			}
		}()
	}
	wg.Wait()
}

func TestIndicesForCodePreservesAllCurrencyPairs(t *testing.T) {
	bot := &ExchangeBot{
		indexMap: map[string]map[CurrencyPair]FiatIndices{
			Coinbase: {
				BTCIndex:  {"USD": 60000},
				USDTIndex: {"USD": 1.0},
			},
		},
	}

	got := bot.indicesForCode("USD")
	pairs := got[Coinbase]
	if len(pairs) != 2 {
		t.Fatalf("expected 2 currency pairs (BTCIndex and USDTIndex) for Coinbase, got %d: %+v", len(pairs), pairs)
	}
	if pairs[BTCIndex] == nil || pairs[BTCIndex].Price != 60000 {
		t.Errorf("BTCIndex = %+v, want Price 60000", pairs[BTCIndex])
	}
	if pairs[USDTIndex] == nil || pairs[USDTIndex].Price != 1.0 {
		t.Errorf("USDTIndex = %+v, want Price 1.0", pairs[USDTIndex])
	}
}
