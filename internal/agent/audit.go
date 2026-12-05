package agent

import (
	"encoding/json"
	"sync"
)

// Audit appends one JSON line per API call (who, from where, what, outcome).
type Audit struct {
	mu sync.Mutex
	w  *Rotating
}

type AuditEntry struct {
	Time   string `json:"ts"`
	Client string `json:"client,omitempty"`
	FP     string `json:"fp,omitempty"`
	IP     string `json:"ip"`
	Source string `json:"source,omitempty"` // mcp | cli | viewer (X-Vds-Source)
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
	Ms     int64  `json:"ms"`
	Bytes  int64  `json:"bytes,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func NewAudit(path string) (*Audit, error) {
	w, err := NewRotating(path, 10<<20, 5)
	if err != nil {
		return nil, err
	}
	return &Audit{w: w}, nil
}

func (a *Audit) Log(e AuditEntry) {
	if a == nil {
		return
	}
	e.Time = ts()
	b, _ := json.Marshal(e)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.w.Write(append(b, '\n'))
}

func (a *Audit) Close() {
	if a != nil {
		a.w.Close()
	}
}
