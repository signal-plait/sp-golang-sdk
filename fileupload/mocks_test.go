package fileupload_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"

	"github.com/signal-plait/sp-golang-sdk/fileupload"
	"github.com/signal-plait/sp-golang-sdk/fileupload/mocks"
)

// The shipped mock must satisfy the interface, new methods included: a customer
// who mocks Service in their own tests would otherwise fail to compile.
var _ fileupload.Service = (*mocks.MockService)(nil)

func TestMockService_CoversTheStatusCalls(t *testing.T) {
	m := mocks.NewMockService(t)
	id := uuid.New()
	m.EXPECT().GetUploadStatus(mock.Anything, mock.Anything).
		Return(&fileupload.UploadStatus{UploadID: id, State: fileupload.StateStored, Terminal: true}, nil)
	m.EXPECT().GetUploadStatuses(mock.Anything, mock.Anything).
		Return(&fileupload.BatchUploadStatus{Unknown: []string{"x"}}, nil)

	st, err := m.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{UploadID: id})
	if err != nil || st.UploadID != id {
		t.Errorf("GetUploadStatus = %+v, %v", st, err)
	}
	batch, err := m.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{})
	if err != nil || len(batch.Unknown) != 1 {
		t.Errorf("GetUploadStatuses = %+v, %v", batch, err)
	}
}
