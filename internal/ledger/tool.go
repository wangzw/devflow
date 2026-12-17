package ledger

import (
	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
)

type tool struct {
	spec      speedhttp.Spec
	operation speedhttp.Declared
	handler   func(s *service) gin.HandlerFunc
}

func (t tool) implemented() bool {
	return t.operation != nil && t.handler != nil
}

func tools() []tool {
	return []tool{
		createTool(),
		updateTool(),
		recordTool(),
		deleteTool(),
		decideTool(),
		raiseTool(),
		resolveTool(),
		showTool(),
	}
}

func createTool() tool { return tool{} }

func updateTool() tool { return tool{} }
