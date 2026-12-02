// Copyright (c) 2018-2021, The Decred developers
// Copyright (c) 2017, The dcrdata developers
// See LICENSE for details.

package pubsub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	exptypes "github.com/decred/dcrdata/v8/explorer/types"
	pstypes "github.com/decred/dcrdata/v8/pubsub/types"
	"golang.org/x/net/websocket"
)

func Test_client_subscribe(t *testing.T) {
	tests := []struct {
		name    string
		cl      *client
		hubMsg  pstypes.HubMessage
		wantErr error
		wantOK  bool
	}{
		{"ping not a sub", newClient(), pstypes.HubMessage{Signal: sigPingAndUserCount}, nil, false},
		{"ok newtx", newClient(), pstypes.HubMessage{Signal: sigNewTx}, nil, true},
		{"ok addr", newClient(), pstypes.HubMessage{
			Signal: sigAddressTx,
			Msg:    &pstypes.AddressMessage{Address: "DsfX4WrSecUwGoRd9B7Lz1JjYssYaVKnjGC"},
		}, nil, true},
		{"bad addr", newClient(), pstypes.HubMessage{
			Signal: sigAddressTx,
			Msg:    pstypes.AddressMessage{Address: "DsfX4WrSecUwGoRd9B7Lz1JjYssYaVKnjGC"},
		}, errors.New("msg.Msg not a string (SigAddressTx): types.AddressMessage"), false},
		{"bad addr", newClient(), pstypes.HubMessage{
			Signal: sigAddressTx,
			Msg:    nil,
		}, errors.New("msg.Msg not a string (SigAddressTx): <nil>"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ok, err := tt.cl.subscribe(tt.hubMsg)
			if (err != nil) != (tt.wantErr != nil) ||
				(err != nil && err.Error() != tt.wantErr.Error()) {
				t.Errorf(`subscribe() error = "%v", wantErr "%v"`, err, tt.wantErr)
				return
			}
			if ok != tt.wantOK {
				t.Errorf("Did not subscribe to %v.", tt.hubMsg)
			}
		})
	}
}

func TestAddTxToBuffer(t *testing.T) {
	wsh := NewWebsocketHub()
	newTxsMsg := pstypes.HubMessage{Signal: sigNewTxs}

	// One subscribed client nearly ready to send, one subscribed client with
	// an empty buffer, and one client that is not subscribed to new txs.
	nearlyFull, empty, notSubd := newClient(), newClient(), newClient()
	for _, cl := range []*client{nearlyFull, empty} {
		if _, err := cl.subscribe(newTxsMsg); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < NewTxBufferSize-1; i++ {
		nearlyFull.newTxs.addTxToBuffer(&exptypes.MempoolTx{})
	}
	for _, cl := range []*client{nearlyFull, empty, notSubd} {
		spoke := make(hubSpoke)
		wsh.clients[&spoke] = cl
	}

	// The result must not depend on map iteration order.
	if !wsh.addTxToBuffer(&exptypes.MempoolTx{}) {
		t.Errorf("addTxToBuffer did not report a full buffer")
	}
	if n := len(nearlyFull.newTxs.t); n != NewTxBufferSize {
		t.Errorf("subscribed client buffer length %d, want %d", n, NewTxBufferSize)
	}
	if n := len(empty.newTxs.t); n != 1 {
		t.Errorf("subscribed client buffer length %d, want 1", n)
	}
	if n := len(notSubd.newTxs.t); n != 0 {
		t.Errorf("unsubscribed client buffer length %d, want 0", n)
	}

	// Unsubscribing discards the buffered transactions.
	if err := nearlyFull.unsubscribe(newTxsMsg); err != nil {
		t.Fatal(err)
	}
	if n := len(nearlyFull.newTxs.t); n != 0 {
		t.Errorf("buffer length after unsubscribe %d, want 0", n)
	}
}

func TestClientDisconnectUnregisters(t *testing.T) {
	psh := &PubSubHub{wsHub: NewWebsocketHub()}
	go psh.wsHub.Run()
	defer psh.wsHub.Stop()

	srv := httptest.NewServer(http.HandlerFunc(psh.WebSocketHandler))
	defer srv.Close()

	waitNumClients := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for psh.wsHub.NumClients() != want {
			if time.Now().After(deadline) {
				t.Fatalf("NumClients = %d, want %d", psh.wsHub.NumClients(), want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	ws, err := websocket.Dial(url, "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	waitNumClients(1)

	// Closing the connection must unregister the client without waiting for
	// the next hub signal (the ping interval is much longer than the wait).
	ws.Close()
	waitNumClients(0)
}

func TestWebSocketHandlerAfterHubStopAndNonWS(t *testing.T) {
	psh := &PubSubHub{wsHub: NewWebsocketHub()}
	go psh.wsHub.Run()
	psh.wsHub.Stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/ps", nil)
		psh.WebSocketHandler(rec, req)
	}()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("WebSocketHandler blocked indefinitely on stopped hub / non-websocket request")
	}
}

func TestStoreMPDataPreMarshalsBroadcast(t *testing.T) {
	psh := &PubSubHub{
		wsHub: NewWebsocketHub(),
		state: &State{},
	}
	inv := &exptypes.MempoolInfo{
		MempoolShort: exptypes.MempoolShort{
			LastBlockHeight: 42,
			NumAll:          7,
		},
	}
	psh.StoreMPData(nil, nil, inv)

	want, err := json.Marshal(inv.MempoolShort)
	if err != nil {
		t.Fatal(err)
	}
	psh.invsMtx.RLock()
	got := psh.invsMsg
	psh.invsMtx.RUnlock()
	if string(got) != string(want) {
		t.Fatalf("cached invsMsg = %s, want %s", got, want)
	}
}

func TestAddressSubReverseIndexDispatch(t *testing.T) {
	wsh := NewWebsocketHub()
	go wsh.Run()
	defer wsh.Stop()

	const addr = "DsfX4WrSecUwGoRd9B7Lz1JjYssYaVKnjGC"
	ch1 := wsh.NewClientHubSpoke()
	ch2 := wsh.NewClientHubSpoke()
	defer func() {
		close(ch1.cl.killed)
		wsh.unregisterGoneClient(ch1)
		close(ch2.cl.killed)
		wsh.unregisterGoneClient(ch2)
	}()

	subMsg := pstypes.HubMessage{
		Signal: sigAddressTx,
		Msg:    &pstypes.AddressMessage{Address: addr},
	}
	if ok, err := ch1.cl.subscribe(subMsg); !ok || err != nil {
		t.Fatalf("subscribe failed: ok=%v err=%v", ok, err)
	}
	wsh.addAddrSub(addr, ch1)

	wsh.HubRelay <- pstypes.HubMessage{
		Signal: sigAddressTx,
		Msg:    &pstypes.AddressMessage{Address: addr, TxHash: "abcd"},
	}

	select {
	case got := <-*ch1.c:
		if got.Signal != sigAddressTx {
			t.Fatalf("client 1 got signal %v, want sigAddressTx", got.Signal)
		}
	case <-time.After(time.Second):
		t.Fatal("subscribed client 1 did not receive sigAddressTx")
	}

	select {
	case got := <-*ch2.c:
		t.Fatalf("unsubscribed client 2 unexpectedly received %v", got)
	case <-time.After(50 * time.Millisecond):
	}

	if err := ch1.cl.unsubscribe(subMsg); err != nil {
		t.Fatal(err)
	}
	wsh.removeAddrSub(addr, ch1.c)

	wsh.addrSubsMtx.RLock()
	remaining := len(wsh.addrSubs)
	wsh.addrSubsMtx.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected addrSubs map to be empty after unsubscribe, got %d entries", remaining)
	}
}

func TestWebsocketHubEvictsSlowClientWithoutBlocking(t *testing.T) {
	wsh := NewWebsocketHub()
	go wsh.Run()
	defer wsh.Stop()

	slow := wsh.NewClientHubSpoke()
	fast := wsh.NewClientHubSpoke()
	defer func() {
		close(slow.cl.killed)
		close(fast.cl.killed)
	}()

	// Fill slow client's 16-slot buffer without reading.
	for range cap(*slow.c) {
		*slow.c <- pstypes.HubMessage{Signal: sigPingAndUserCount}
	}

	start := time.Now()
	wsh.HubRelay <- pstypes.HubMessage{Signal: sigPingAndUserCount}

	// Fast client must receive the broadcast immediately (nowhere near 5s).
	select {
	case <-*fast.c:
	case <-time.After(time.Second):
		t.Fatal("fast client stalled behind slow client")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("broadcast took %v, expected immediate eviction of slow client", elapsed)
	}

	// Slow client's channel must be closed after eviction.
	for range cap(*slow.c) {
		<-*slow.c
	}
	if _, ok := <-*slow.c; ok {
		t.Fatal("expected slow client channel to be closed after eviction")
	}

	// Per-client address subscription limit must reject excess subscriptions.
	cl := newClient()
	for i := 0; i < maxClientAddrs; i++ {
		if _, err := cl.subscribe(pstypes.HubMessage{
			Signal: sigAddressTx,
			Msg:    &pstypes.AddressMessage{Address: strings.Repeat("a", 30) + string(rune(i/100+'0')) + string(rune((i/10)%10+'0')) + string(rune(i%10+'0'))},
		}); err != nil {
			t.Fatalf("subscribe %d failed unexpectedly: %v", i, err)
		}
	}
	if _, err := cl.subscribe(pstypes.HubMessage{
		Signal: sigAddressTx,
		Msg:    &pstypes.AddressMessage{Address: "overflow-address"},
	}); err == nil {
		t.Fatal("expected error when exceeding maxClientAddrs")
	}
}
