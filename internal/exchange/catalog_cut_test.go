package exchange

import "testing"

func TestCatalogSaysWhenTheOtherServerSentOnlyPartOfItsLibrary(t *testing.T) {
	// The other server counts three movies and two shows but only two movies and one show arrived.
	cut := `{"server_id":"vbr-a","movies_count":3,"tv_count":2,"items":[
		{"item_id":"a","media_type":"movie","title":"Alpha"},
		{"item_id":"b","media_type":"movie","title":"Beta"},
		{"item_id":"c","media_type":"tv","title":"Show","season":1,"episode":1},
		{"item_id":"d","media_type":"tv","title":"show","season":1,"episode":2}]}`
	cat, err := decodeBoundedRemoteCatalog([]byte(cut))
	if err != nil {
		t.Fatal(err)
	}
	if !cat.Truncated {
		t.Fatalf("catalog with fewer titles than the other server counts is not marked as cut")
	}

	whole := `{"server_id":"vbr-a","movies_count":2,"tv_count":1,"items":[
		{"item_id":"a","media_type":"movie","title":"Alpha"},
		{"item_id":"b","media_type":"movie","title":"Beta"},
		{"item_id":"c","media_type":"tv","title":"Show","season":1,"episode":1},
		{"item_id":"d","media_type":"tv","title":"show","season":1,"episode":2}]}`
	cat, err = decodeBoundedRemoteCatalog([]byte(whole))
	if err != nil {
		t.Fatal(err)
	}
	if cat.Truncated {
		t.Fatalf("complete catalog is marked as cut")
	}

	told := `{"server_id":"vbr-a","movies_count":1,"tv_count":0,"truncated":true,"total_items":9000,"items":[
		{"item_id":"a","media_type":"movie","title":"Alpha"}]}`
	cat, err = decodeBoundedRemoteCatalog([]byte(told))
	if err != nil {
		t.Fatal(err)
	}
	if !cat.Truncated || cat.TotalItems != 9000 {
		t.Fatalf("truncated=%v total_items=%d, want true and 9000", cat.Truncated, cat.TotalItems)
	}
}
