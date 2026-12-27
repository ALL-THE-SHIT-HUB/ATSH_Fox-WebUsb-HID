package usb

import (
	"context"
	"errors"
)

var (
	ErrIO            = errors.New("USB I/O")
	ErrNotFound      = errors.New("USB device not found")
	ErrUnsupported   = errors.New("USB operation unsupported")
	ErrTimeout       = errors.New("USB timeout")
	ErrResourceLimit = errors.New("USB resource limit")
)

type Backend interface {
	Scan() ([]Device, error)
	Open(id string) (Handle, error)
	Close() error
}

type Handle interface {
	Configuration() (*uint8, error)
	SelectConfiguration(uint8) error
	Claim(uint8) error
	Release(uint8) error
	SelectAlternate(uint8, uint8) error
	Transfer(context.Context, TransferRequest) (TransferResult, error)
	ClearHalt(uint8) error
	Reset() error
	Close() error
}

type Device struct {
	ID                 string     `json:"device"`
	Descriptor         Descriptor `json:"descriptor"`
	ConfigurationValue *uint8     `json:"configurationValue"`
}

type Descriptor struct {
	VendorID         uint16          `json:"vendorId"`
	ProductID        uint16          `json:"productId"`
	BCDUSB           uint16          `json:"bcdUSB"`
	BCDDevice        uint16          `json:"bcdDevice"`
	DeviceClass      uint8           `json:"deviceClass"`
	DeviceSubclass   uint8           `json:"deviceSubclass"`
	DeviceProtocol   uint8           `json:"deviceProtocol"`
	ManufacturerName *string         `json:"manufacturerName"`
	ProductName      *string         `json:"productName"`
	SerialNumber     *string         `json:"serialNumber"`
	Configurations   []Configuration `json:"configurations"`
}

type Configuration struct {
	ConfigurationValue uint8       `json:"configurationValue"`
	ConfigurationName  *string     `json:"configurationName"`
	Interfaces         []Interface `json:"interfaces"`
}

type Interface struct {
	InterfaceNumber uint8       `json:"interfaceNumber"`
	Alternates      []Alternate `json:"alternates"`
}

type Alternate struct {
	AlternateSetting  uint8      `json:"alternateSetting"`
	InterfaceClass    uint8      `json:"interfaceClass"`
	InterfaceSubclass uint8      `json:"interfaceSubclass"`
	InterfaceProtocol uint8      `json:"interfaceProtocol"`
	InterfaceName     *string    `json:"interfaceName"`
	Endpoints         []Endpoint `json:"endpoints"`
}

type EndpointType = string

type Endpoint struct {
	EndpointNumber uint8        `json:"endpointNumber"`
	Direction      string       `json:"direction"`
	Type           EndpointType `json:"type"`
	PacketSize     uint16       `json:"packetSize"`
}

type ControlSetup struct {
	RequestType string `json:"requestType"`
	Recipient   string `json:"recipient"`
	Request     uint8  `json:"request"`
	Value       uint16 `json:"value"`
	Index       uint16 `json:"index"`
}

type TransferRequest struct {
	Setup   *ControlSetup
	Address uint8
	In      bool
	Data    []byte
	Type    EndpointType
}

type TransferResult struct {
	Status string
	Count  int
}
