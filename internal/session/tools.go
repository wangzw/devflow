package session

import (
	"context"
	"strings"

	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

type sessionRegisterRequest struct {
	Name      string `json:"name" required:"true" description:"会话在 Claude Code 里的会话名，不能为空"`
	Directory string `json:"directory" description:"会话所在目录的绝对路径，可以是仓库的子目录或 worktree；和 project 一起写，不在 git 仓库里时两个都不写"`
	Project   string `json:"project" description:"目录所属的项目，写成 owner/repo；和 directory 一起写，不在 git 仓库里时两个都不写"`
	Takeover  bool   `json:"takeover" description:"只在确认同名的会话是同一个会话时写 true；同名的会话仍在线时也接替它的登记"`
}

type sessionRenameRequest struct {
	To        string `json:"to" required:"true" description:"新名字，不能为空"`
	From      string `json:"from" description:"上次登记的名字；会话退出之后换了名字再启动时写，改名的同时完成登记"`
	Directory string `json:"directory" description:"会话所在目录的绝对路径，可以是仓库的子目录或 worktree；写 from 时才能写，和 project 一起写；不在 git 仓库里时两个都不写"`
	Project   string `json:"project" description:"目录所属的项目，写成 owner/repo；写 from 时才能写，和 directory 一起写；不在 git 仓库里时两个都不写"`
	Takeover  bool   `json:"takeover" description:"只在确认同名的会话是同一个会话时写 true；写了 from 且名为 from 的会话仍在线时用来接替"`
}

type sessionResponse struct {
	Name      string  `json:"name" required:"true" description:"会话现在的名字"`
	Project   *string `json:"project" required:"true" nullable:"true" description:"会话的默认项目全名，没有时为 null"`
	Directory *string `json:"directory" required:"true" nullable:"true" description:"会话登记时所在的目录，没有时为 null"`
}

var sessionRegisterOperation = speedhttp.NewOperation[sessionRegisterRequest, sessionResponse](
	"session.register",
	"POST",
	"/session/register",
	"登记本会话的名字",
	"登记本会话的名字。directory 和 project 要一起写，会话不在 git 仓库里时两个都不写。takeover 只在确认同名的是同一个会话时写 true。",
	&speedhttp.RequestBody{MediaType: "application/json", Required: true, Description: "登记参数"},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "登记成功"}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

var sessionRenameOperation = speedhttp.NewOperation[sessionRenameRequest, sessionResponse](
	"session.rename",
	"POST",
	"/session/rename",
	"把会话的名字改为新名字",
	"把会话的名字改为 to。会话退出之后换了名字再启动时写 from，改名的同时完成登记；由 from 完成登记时 directory 和 project 要一起写，会话不在 git 仓库里时两个都不写，没有写 from 时不能写 directory、project 或 takeover。takeover 只在确认同名的是同一个会话时写 true。",
	&speedhttp.RequestBody{MediaType: "application/json", Required: true, Description: "改名参数"},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "改名成功"}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

func validateDirectoryPair(directory, project string) error {
	if directory == "" && project == "" {
		return nil
	}
	if directory == "" {
		return apperr.New(apperr.InvalidArgument, "directory 和 project 要一起写，缺少 directory")
	}
	if project == "" {
		return apperr.New(apperr.InvalidArgument, "directory 和 project 要一起写，缺少 project")
	}
	return nil
}

func (s *service) buildClaim(ctx context.Context, directory, project string, takeover bool) (claim, error) {
	c := claim{
		Key:      callFrom(ctx).key(),
		Takeover: takeover,
	}
	if directory == "" && project == "" {
		return c, nil
	}
	clone, located, err := s.ext.Locate(ctx, directory)
	if err != nil {
		return claim{}, err
	}
	if !strings.EqualFold(located, project) {
		return claim{}, apperr.New(apperr.ProjectMismatch, "目录实际属于项目 %s，参数写的 project 是 %s", located, project)
	}
	c.Directory = directory
	c.Clone = clone
	c.Project = located
	return c, nil
}

func validateRegisterRequest(in sessionRegisterRequest) error {
	if in.Name == "" {
		return apperr.New(apperr.InvalidArgument, "name 不能为空")
	}
	return validateDirectoryPair(in.Directory, in.Project)
}

func validateRenameRequest(in sessionRenameRequest) error {
	if in.To == "" {
		return apperr.New(apperr.InvalidArgument, "to 不能为空")
	}
	if in.From == "" {
		if in.Directory != "" || in.Project != "" {
			return apperr.New(apperr.InvalidArgument, "没有写 from 时不能写 directory 或 project")
		}
		if in.Takeover {
			return apperr.New(apperr.InvalidArgument, "没有写 from 时不能写 takeover")
		}
	}
	return validateDirectoryPair(in.Directory, in.Project)
}

func sessionResponseFrom(result claimed) sessionResponse {
	out := sessionResponse{Name: result.Session.Name}
	if result.Project.Name != "" {
		project := result.Project.Name
		out.Project = &project
	}
	if result.Session.Directory != "" {
		directory := result.Session.Directory
		out.Directory = &directory
	}
	return out
}

func (s *service) handleRegister(ctx context.Context, in sessionRegisterRequest) (sessionResponse, error) {
	if callFrom(ctx).key() == "" {
		return sessionResponse{}, errNoKey()
	}
	if err := validateRegisterRequest(in); err != nil {
		return sessionResponse{}, err
	}
	c, err := s.buildClaim(ctx, in.Directory, in.Project, in.Takeover)
	if err != nil {
		return sessionResponse{}, err
	}
	result, err := s.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
		return s.register(tx, in.Name, c)
	})
	if err != nil {
		return sessionResponse{}, err
	}
	callFrom(ctx).noteSession(result.Session.Name, result.Project.Name)
	return sessionResponseFrom(result), nil
}

func (s *service) handleRename(ctx context.Context, in sessionRenameRequest) (sessionResponse, error) {
	if callFrom(ctx).key() == "" {
		return sessionResponse{}, errNoKey()
	}
	if err := validateRenameRequest(in); err != nil {
		return sessionResponse{}, err
	}
	c, err := s.buildClaim(ctx, in.Directory, in.Project, in.Takeover)
	if err != nil {
		return sessionResponse{}, err
	}
	result, err := s.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
		return s.rename(tx, in.To, in.From, c)
	})
	if err != nil {
		return sessionResponse{}, err
	}
	callFrom(ctx).noteSession(result.Session.Name, result.Project.Name)
	return sessionResponseFrom(result), nil
}
