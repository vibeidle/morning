package http

import (
	"context"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func singleAuthorization(c *gin.Context) string {
	values := c.Request.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

// channelSession checks every direct request, or the credential pinned to its reverse connection.
func (s *Service) channelSession(c *gin.Context) {
	if err := s.channels.AuthorizeBound(c.Request.Context()); err != nil {
		basehttp.Fail(c, err)
		return
	}
	if _, ok := s.channels.GetBoundInfo(c.Request.Context()); ok {
		c.Next()
		return
	}
	err := s.channels.WithRequest(c.Request.Context(), singleAuthorization(c), c.Request.Context().Value(channelSocketKey{}) == true, base.ChannelID(c.GetHeader("X-Channel-ID")), c.GetHeader("X-Finger"), func(ctx context.Context, _ model.Channel) error {
		c.Request = c.Request.WithContext(ctx)
		c.Next()
		return nil
	})
	if err != nil {
		basehttp.Fail(c, err)
	}
}
