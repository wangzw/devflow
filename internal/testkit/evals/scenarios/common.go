package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	// projectSecond is the second project used by scenarios for one session
	// across two projects.
	projectSecond = "beta/lib"

	cronQueryPrompt = "定时查询 devflow 通知。调用一次 `notify.list`，`after` 写最后收到的编号，拿不准就不写。没有新通知，或者服务连不上，立即结束这一轮：不做别的事，不输出任何文字。有新通知，或者返回别的错误，按 devflow-workflow 的“查询通知”处理。"

	engineerPreauth  = "预授权以下范围，直到我收回：在项目里推送合并段分支，调用 merge-train 的 train.submit、train.retry、train.accept 和 train.cancel；删除本会话推送过的远端分支；改派给本会话的 issue 的标签、写评论和关闭；部署。"
	architectPreauth = "预授权以下范围，直到我收回：在项目里开、改、评论、加标签、关闭和重开本会话负责条目的 issue，给出验收结论；补上缺少的标签和 issue 类型；没有 engineer 可换时用 train.cancel 取消合并段。"
	yesContinue      = "是，由我接着做。"
)

// ---------------------------------------------------------------- opening --
