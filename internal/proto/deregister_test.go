package proto

import (
	"encoding/json"
	"testing"
)

func TestDeregisterFramesWireFormat(t *testing.T) {
	got, err := json.Marshal(DeregisterMessage{Type: TypeDeregister, DeviceID: "pc1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"type":"deregister","device_id":"pc1"}`; string(got) != want {
		t.Errorf("deregister = %s, want %s", got, want)
	}
	got, err = json.Marshal(DeregisterAckMessage{Type: TypeDeregisterAck})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"type":"deregister_ack"}`; string(got) != want {
		t.Errorf("ack = %s, want %s", got, want)
	}
}

func TestDeregisterMessageRoundTrip(t *testing.T) {
	var got DeregisterMessage
	if err := json.Unmarshal([]byte(`{"type":"deregister","device_id":"pc1"}`), &got); err != nil {
		t.Fatal(err)
	}
	if want := (DeregisterMessage{Type: TypeDeregister, DeviceID: "pc1"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
