package xapi

import "testing"

func TestResponseJSON(t *testing.T) {
	r := &Response{Body: []byte(`{"data":{"id":"1"}}`)}
	var v struct {
		Data struct{ ID string } `json:"data"`
	}
	if err := r.JSON(&v); err != nil || v.Data.ID != "1" {
		t.Fatalf("JSON = %v %+v", err, v)
	}
	if err := (&Response{Body: []byte("nope")}).JSON(&v); err == nil {
		t.Fatal("want error")
	}
	if len(AllSchemes) != 3 || AllSchemes[0] != OAuth1 || AllSchemes[1] != OAuth2 || AllSchemes[2] != Bearer {
		t.Fatalf("AllSchemes = %v", AllSchemes)
	}
}
