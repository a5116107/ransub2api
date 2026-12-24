package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppOAuthRejectOwnershipInput(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"client_id":"example","user_id":42}`))
	require.False(t, appJSON(c, &service.AppRequest{}))
	require.Empty(t, dto.APIKeyFromService(&service.APIKey{Key: "app:locator"}).Key)
	require.Equal(t, "personal", dto.APIKeyFromService(&service.APIKey{Key: "personal"}).Key)
}
