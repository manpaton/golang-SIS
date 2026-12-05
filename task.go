package main

type Status string

const (
	StatusPending    Status = "pending"
	StatusQueued     Status = "queued"
	StatusProcessing Status = "processing"
	StatusCompleted  Status = "completed"
	StatusCanceled   Status = "canceled"
	StatusFailed     Status = "failed"
)

type Result struct {
	Length    int  `json:"length"`
	HasDigit  bool `json:"has_digit"`
	HasUpper  bool `json:"has_upper"`
	HasSymbol bool `json:"has_symbol"`
}

type Task struct {
	ID       int     `json:"id"`
	Password string  `json:"-"`
	Status   Status  `json:"status"`
	Result   *Result `json:"result,omitempty"`
	Error    string  `json:"error,omitempty"`
}
