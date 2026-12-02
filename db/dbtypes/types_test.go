package dbtypes

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

const (
	trefUNIX = 1454954400
	trefStr  = "2016-02-08T12:00:00-06:00"
)

var (
	// Two times in different locations for the same instant in time.
	trefLocal = time.Unix(trefUNIX, 0).Local()
	trefUTC   = time.Unix(trefUNIX, 0).UTC()
)

func TestTimeDefMarshal(t *testing.T) {
	tref := time.Unix(trefUNIX, 0)
	trefJSON := `"` + tref.Format(timeDefFmtJS) + `"`
	t.Log(trefJSON)

	timedef := &TimeDef{
		T: tref,
	}
	jsonTime, err := timedef.MarshalJSON()
	if err != nil {
		t.Errorf("MarshalJSON failed: %v", err)
	}

	if string(jsonTime) != trefJSON {
		t.Errorf("expected %s, got %s", trefJSON, string(jsonTime))
	}
}

func TestTimeDefUnmarshal(t *testing.T) {
	// A TimeDef should JSON round-trip: marshal then unmarshal yields the same
	// instant, normalized to UTC.
	orig := NewTimeDef(time.Unix(trefUNIX, 0))

	b, err := json.Marshal(&orig)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	var got TimeDef
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if !got.T.Equal(orig.T) {
		t.Errorf("round-trip mismatch: got %v, want %v", got.T, orig.T)
	}
	if got.T.Location() != time.UTC {
		t.Errorf("UnmarshalJSON should yield a UTC time, got %v", got.T.Location())
	}

	// Also verify round-tripping inside an enclosing struct, the situation that
	// previously failed because TimeDef had no UnmarshalJSON. The pointer-receiver
	// MarshalJSON only applies to addressable values, so marshal via a pointer
	// (as the codebase does), otherwise json falls back to default struct
	// encoding of the embedded time.Time.
	type wrapper struct {
		When TimeDef `json:"when"`
	}
	wb, err := json.Marshal(&wrapper{When: orig})
	if err != nil {
		t.Fatalf("Marshal wrapper failed: %v", err)
	}
	var w wrapper
	if err := json.Unmarshal(wb, &w); err != nil {
		t.Fatalf("Unmarshal wrapper failed: %v", err)
	}
	if !w.When.T.Equal(orig.T) {
		t.Errorf("wrapper round-trip mismatch: got %v, want %v", w.When.T, orig.T)
	}
}

func TestNewTimeDef(t *testing.T) {
	// Create a time with Local location.
	tref, err := time.Parse(time.RFC3339, trefStr)
	if err != nil {
		t.Error(err)
	}
	tref = tref.Local()

	// Create the TimeDef, and verify that the location is now UTC.
	td := NewTimeDef(tref)
	if td.T.Location() != time.UTC {
		t.Errorf("NewTimeDef should return a time in UTC (not local).")
	}

	t.Log(td)
}

func TestTimeDef_Value(t *testing.T) {
	// Create the TimeDef from a Local time.
	td := NewTimeDef(trefLocal)
	// Verify the Location of the time returned by Value is UTC.
	tdSqlValue, _ := td.Value()
	tdSqlTime, ok := tdSqlValue.(time.Time)
	if !ok {
		t.Error("not a time.Time")
	}
	t.Log(tdSqlTime)
	if tdSqlTime.Location() != time.UTC {
		t.Errorf("TimeDef.Value should return a UTC time.")
	}

	// Create the TimeDef from the equivalent time in UTC.
	td2 := NewTimeDef(trefUTC)
	// Verify the Location of the time returned by Value is UTC.
	tdSqlValue2, _ := td2.Value()
	tdSqlTime2, ok := tdSqlValue2.(time.Time)
	if !ok {
		t.Error("not a time.Time")
	}
	t.Log(tdSqlTime2)
	if tdSqlTime2.Location() != time.UTC {
		t.Errorf("TimeDef.Value should return a UTC time.")
	}

	// Verify the string formats of the time.Time are the same.
	if tdSqlTime.String() != tdSqlTime2.String() {
		t.Errorf("time strings do not match: %s != %s",
			tdSqlTime.String(), tdSqlTime2.String())
	}

	// Verify the instants in time are the same.
	if tdSqlTime.Unix() != tdSqlTime2.Unix() {
		t.Logf("unix epoch times do not match: %d != %d",
			tdSqlTime.Unix(), tdSqlTime2.Unix())
	}

	// Create the TimeDef from a Local time, but do not use the constructor.
	// This shows that Value will ensure the correct time.Time in UTC for sql
	// regardless of the location of TimeDef.T.
	td3 := TimeDef{T: trefLocal}
	// Verify the Location of the time returned by Value is UTC.
	tdSqlValue3, _ := td3.Value()
	tdSqlTime3, ok := tdSqlValue3.(time.Time)
	if !ok {
		t.Error("not a time.Time")
	}
	t.Log(tdSqlTime3)
	if tdSqlTime3.Location() != time.UTC {
		t.Errorf("TimeDef.Value should return a UTC time.")
	}
}

func TestTimeDef_Scan(t *testing.T) {
	// Scan the reference time with Local Location.
	var td TimeDef
	err := td.Scan(trefLocal)
	if err != nil {
		t.Fatal(err)
	}

	// TimeDef.T location should be stored as UTC.
	if td.T.Location() != time.UTC {
		t.Errorf("TimeDef.Value should return a UTC time.")
	}

	t.Log(td)

	// Scan the reference time with UTC Location.
	var td2 TimeDef
	err = td2.Scan(trefUTC)
	if err != nil {
		t.Fatal(err)
	}

	// TimeDef.T location should be stored as UTC.
	if td2.T.Location() != time.UTC {
		t.Errorf("TimeDef.Value should return a UTC time.")
	}

	t.Log(td)

	// Ensure they are the same instant in time.
	if td.T.Unix() != td2.T.Unix() {
		t.Logf("unix epoch times do not match: %d != %d",
			td.T.Unix(), td2.T.Unix())
	}

	// Verify the string formats of the time.Time are the same.
	if td.T.String() != td2.T.String() {
		t.Errorf("time strings do not match: %s != %s",
			td.T.String(), td2.T.String())
	}

	// Scan with an unsupported type.
	var td3 TimeDef
	err = td3.Scan(trefUNIX)
	if err == nil {
		t.Fatal("TimeDef.Scan(int64) should have failed")
	}
}

func TestChainHashArray2_Value(t *testing.T) {
	tests := []struct {
		name    string
		a       ChainHashArray2
		want    string
		wantErr bool
	}{
		{
			"ok",
			ChainHashArray2{ChainHash{1, 2, 3}, ChainHash{4, 5, 6}},
			`{"\\x0000000000000000000000000000000000000000000000000000000000030201","\\x0000000000000000000000000000000000000000000000000000000000060504"}`,
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.a.Value()
			if (err != nil) != tt.wantErr {
				t.Errorf("ChainHashArray2.Value() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("Want =  \"%s\", got = \"%s\"", tt.want, got)
			}
		})
	}
}

func TestSliceAddressUnspentCreditRowsAndMergeClamp(t *testing.T) {
	spent := &AddressRow{
		Address:        "addr1",
		TxHash:         ChainHash{1},
		IsFunding:      true,
		MatchingTxHash: &ChainHash{9}, // non-nil => spent
	}
	unspent := &AddressRow{
		Address:   "addr1",
		TxHash:    ChainHash{2},
		IsFunding: true,
	}
	got := SliceAddressUnspentCreditRows([]*AddressRow{spent, unspent}, 10, 0)
	if len(got) != 1 || got[0].TxHash != unspent.TxHash {
		t.Fatalf("SliceAddressUnspentCreditRows returned spent row: got %+v, want only unspent", got)
	}
	gotAllCredits := SliceAddressCreditRows([]*AddressRow{spent, unspent}, 10, 0)
	if len(gotAllCredits) != 2 {
		t.Fatalf("SliceAddressCreditRows = %d rows, want 2 (spent + unspent)", len(gotAllCredits))
	}

	// MergeRowsRange and MergeRowsCompactRange with huge offset/N on 1-row input
	// must clamp pre-allocation rather than panic/OOM.
	merged, err := MergeRowsRange([]*AddressRow{unspent}, 1<<30, 1<<30, AddrMergedTxn)
	if err != nil || len(merged) != 0 {
		t.Fatalf("MergeRowsRange huge offset = (%v, %v), want empty nil err", merged, err)
	}
	mergedC := MergeRowsCompactRange([]*AddressRowCompact{{Address: "addr1", TxHash: ChainHash{2}, IsFunding: true}}, 1<<30, 1<<30, AddrMergedTxn)
	if len(mergedC) != 0 {
		t.Fatalf("MergeRowsCompactRange huge offset = %v, want empty", mergedC)
	}
}

func TestMergeSortedRowsCompactRange(t *testing.T) {
	// Rows sorted non-increasing by TxBlockTime, including a multi-row tx
	// (txB) whose rows are split across another tx (txC) at the exact
	// boundary timestamp (t=900) where len(mergedRows) reaches N.
	txA := ChainHash{1}
	txB := ChainHash{2}
	txC := ChainHash{3}
	txD := ChainHash{4}
	txE := ChainHash{5}

	rows := []*AddressRowCompact{
		{Address: "addr1", TxBlockTime: 1000, TxHash: txA, IsFunding: true, Value: 100},
		{Address: "addr1", TxBlockTime: 1000, TxHash: txA, IsFunding: false, Value: 40},
		{Address: "addr1", TxBlockTime: 900, TxHash: txB, IsFunding: true, Value: 50},
		{Address: "addr1", TxBlockTime: 900, TxHash: txC, IsFunding: true, Value: 75},
		{Address: "addr1", TxBlockTime: 900, TxHash: txB, IsFunding: true, Value: 25}, // boundary-time continuation of txB
		{Address: "addr1", TxBlockTime: 900, TxHash: txB, IsFunding: false, Value: 10},
		{Address: "addr1", TxBlockTime: 800, TxHash: txD, IsFunding: true, Value: 200},
		{Address: "addr1", TxBlockTime: 700, TxHash: txE, IsFunding: false, Value: 300},
	}

	views := []AddrTxnViewType{AddrMergedTxn, AddrMergedTxnCredit, AddrMergedTxnDebit}
	for _, view := range views {
		for offset := 0; offset <= 4; offset++ {
			for n := 0; n <= 4; n++ {
				want := MergeRowsCompactRange(rows, n, offset, view)
				got := MergeSortedRowsCompactRange(rows, n, offset, view)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("MergeSortedRowsCompactRange(N=%d, offset=%d, view=%v) = %+v, want %+v",
						n, offset, view, got, want)
				}
			}
		}
	}

	// Verify boundary-time continuation of txB was merged when N=2, offset=0.
	got := MergeSortedRowsCompactRange(rows, 2, 0, AddrMergedTxn)
	if len(got) != 2 || got[1].TxHash != txB || got[1].AtomsCredit != 75 || got[1].AtomsDebit != 10 || got[1].MergedCount != 3 {
		t.Fatalf("boundary-time merge failed: got %+v", got)
	}
}
