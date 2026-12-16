package proto

// DeregisterMessage is the frame of TypeDeregister: the Agent asks the
// Gateway to forget its device. The Gateway honors it only for the
// device_id of the session it arrives on.
type DeregisterMessage struct {
	Type     string `json:"type"`
	DeviceID string `json:"device_id"`
}

// DeregisterAckMessage is the frame of TypeDeregisterAck: the Gateway has
// removed the device.
type DeregisterAckMessage struct {
	Type string `json:"type"`
}
