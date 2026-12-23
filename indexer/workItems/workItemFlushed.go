package workItems

type itemFlushed struct {
	flushed chan<- struct{}
}

// NewItemFlushed creates a work item that saves nothing, and closes flushed when its turn comes:
// every item queued before it is saved then
func NewItemFlushed(flushed chan<- struct{}) WorkItemHandler {
	return &itemFlushed{
		flushed: flushed,
	}
}

// Save signals that the items before this one are saved
func (wif *itemFlushed) Save() error {
	close(wif.flushed)

	return nil
}

// IsInterfaceNil returns true if there is no value under the interface
func (wif *itemFlushed) IsInterfaceNil() bool {
	return wif == nil
}
