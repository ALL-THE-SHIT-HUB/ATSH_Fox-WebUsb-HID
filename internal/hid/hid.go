// Package hid provides the native-driver portion of ATSH_Fox-WebUsb-HID's WebHID support.
package hid

const (
	maxReportSize     = 4096 // payload bytes, not counting the HIDAPI report ID slot
	maxDescriptorSize = 4096
)

type Backend interface {
	Scan() ([]Candidate, error)
	Open(Candidate) (Handle, error)
	Close()
}

// Candidate identifies an interface in the current backend snapshot. Its key
// is valid only while that attachment remains present in this backend.
type Candidate struct {
	Key        string     `json:"-"`
	Descriptor Descriptor `json:"descriptor"`
	identity   *attachment
}

type Descriptor struct {
	VendorID    uint16       `json:"vendorId"`
	ProductID   uint16       `json:"productId"`
	ProductName string       `json:"productName"`
	Collections []Collection `json:"collections"`
}

type Collection struct {
	UsagePage      uint16       `json:"usagePage"`
	Usage          uint16       `json:"usage"`
	Type           uint8        `json:"type"`
	Children       []Collection `json:"children"`
	InputReports   []Report     `json:"inputReports"`
	OutputReports  []Report     `json:"outputReports"`
	FeatureReports []Report     `json:"featureReports"`
}

type Report struct {
	ReportID uint8        `json:"reportId"`
	Items    []ReportItem `json:"items"`
}

type ReportItem struct {
	IsAbsolute                bool     `json:"isAbsolute"`
	IsArray                   bool     `json:"isArray"`
	IsBufferedBytes           bool     `json:"isBufferedBytes"`
	IsConstant                bool     `json:"isConstant"`
	IsLinear                  bool     `json:"isLinear"`
	IsRange                   bool     `json:"isRange"`
	IsVolatile                bool     `json:"isVolatile"`
	HasNull                   bool     `json:"hasNull"`
	HasPreferredState         bool     `json:"hasPreferredState"`
	Wrap                      bool     `json:"wrap"`
	Usages                    []uint32 `json:"usages,omitempty"`
	UsageMinimum              *uint32  `json:"usageMinimum,omitempty"`
	UsageMaximum              *uint32  `json:"usageMaximum,omitempty"`
	ReportSize                uint16   `json:"reportSize"`
	ReportCount               uint16   `json:"reportCount"`
	UnitExponent              int8     `json:"unitExponent"`
	UnitSystem                string   `json:"unitSystem"`
	LengthExponent            int8     `json:"unitFactorLengthExponent"`
	MassExponent              int8     `json:"unitFactorMassExponent"`
	TimeExponent              int8     `json:"unitFactorTimeExponent"`
	TemperatureExponent       int8     `json:"unitFactorTemperatureExponent"`
	CurrentExponent           int8     `json:"unitFactorCurrentExponent"`
	LuminousIntensityExponent int8     `json:"unitFactorLuminousIntensityExponent"`
	LogicalMinimum            int32    `json:"logicalMinimum"`
	LogicalMaximum            int32    `json:"logicalMaximum"`
	PhysicalMinimum           int32    `json:"physicalMinimum"`
	PhysicalMaximum           int32    `json:"physicalMaximum"`
	Strings                   []string `json:"strings"`
}

type Handle interface {
	// Read is nonblocking. A nil report and nil error means no input was ready.
	Read() (*Input, error)
	Send(reportID uint8, data []byte, feature bool) error
	Receive(reportID uint8) ([]byte, error)
	Close()
}

type Input struct {
	ReportID uint8  `json:"reportId"`
	Data     []byte `json:"data"`
}
