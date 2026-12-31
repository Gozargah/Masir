package xray

import "testing"

// An outbound's own mark would replace the one that keeps a probe out of the tunnel.
func TestProbesDropTheMarksOfOutbounds(t *testing.T) {
	got, err := withoutSocketMarks([]byte(`{"outbounds":[
		{"tag":"a","streamSettings":{"sockopt":{"mark":255,"tcpFastOpen":true},"network":"xhttp",
			"xhttpSettings":{"extra":{"downloadSettings":{"sockopt":{"Mark":255}}}}}},
		{"tag":"b","settings":{"mark":12345678901234567890}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"outbounds":[{"streamSettings":{"network":"xhttp","sockopt":{"tcpFastOpen":true},` +
		`"xhttpSettings":{"extra":{"downloadSettings":{"sockopt":{}}}}},"tag":"a"},` +
		`{"settings":{"mark":12345678901234567890},"tag":"b"}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
