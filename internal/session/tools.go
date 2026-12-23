package session

import (
	"context"
	"strings"
	"unicode"

	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

type sessionRegisterRequest struct {
	Name         string `json:"name" required:"true" description:"Session name in Claude Code; cannot be empty"`
	Directory    string `json:"directory" description:"Absolute path of the session directory; may be a subdirectory or worktree of a repository. Write together with project; omit both outside a git repository"`
	Project      string `json:"project" description:"Project that owns the directory, written as owner/repo. Write together with directory; omit both outside a git repository"`
	Takeover     bool   `json:"takeover" description:"Write true only when the session with the same name is known to be the same session; also takes over its registration when that session is still online"`
	PeersAddress string `json:"peers_address" description:"Unique peers address reported by the session, read from peers list_agents self_unique_address. At most 1024 bytes, no control characters; an empty string is treated as omitted"`
}

type sessionRenameRequest struct {
	To           string `json:"to" required:"true" description:"New name; cannot be empty"`
	From         string `json:"from" description:"Previously registered name; set when restarting with a new name after the session exited, to rename and register at the same time"`
	Directory    string `json:"directory" description:"Absolute path of the session directory; may be a subdirectory or worktree of a repository. Set only with from; write together with project; omit both outside a git repository"`
	Project      string `json:"project" description:"Project that owns the directory, written as owner/repo. Set only with from; write together with directory; omit both outside a git repository"`
	Takeover     bool   `json:"takeover" description:"Write true only when the session with the same name is known to be the same session; with from set, takes over when the session named from is still online"`
	PeersAddress string `json:"peers_address" description:"Unique peers address reported by the session, read from peers list_agents self_unique_address; accepted with or without from. At most 1024 bytes, no control characters; an empty string is treated as omitted"`
}

type sessionResponse struct {
	Name       string  `json:"name" required:"true" description:"Current session name"`
	Project    *string `json:"project" required:"true" nullable:"true" description:"Default project full name of the session; null when none"`
	Directory  *string `json:"directory" required:"true" nullable:"true" description:"Directory where the session registered; null when none"`
	PeersTopic *string `json:"peers_topic,omitempty" description:"Name of the service's dedicated peers topic to join; omitted when peers is not assembled or has no topic"`
}

var sessionRegisterOperation = speedhttp.NewOperation[sessionRegisterRequest, sessionResponse](
	"session.register",
	"POST",
	"/session/register",
	"Register this session's name",
	"Register this session's name. Write directory and project together; omit both when the session is outside a git repository. Write takeover true only when the session with the same name is known to be the same session.",
	&speedhttp.RequestBody{MediaType: "application/json", Required: true, Description: "Registration parameters"},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "Registration succeeded"}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

var sessionRenameOperation = speedhttp.NewOperation[sessionRenameRequest, sessionResponse](
	"session.rename",
	"POST",
	"/session/rename",
	"Rename the session to a new name",
	"Rename the session to the given name. When restarting with a new name after the session exited, set from to rename and register at the same time. When from completes registration, write directory and project together, or omit both when the session is outside a git repository; without from, do not set directory, project, or takeover. Write takeover true only when the session with the same name is known to be the same session.",
	&speedhttp.RequestBody{MediaType: "application/json", Required: true, Description: "Rename parameters"},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "Rename succeeded"}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

const maxPeersFieldBytes = 1024

func validPeersField(value string) bool {
	if len(value) > maxPeersFieldBytes {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validatePeersAddress(address string) error {
	if address == "" || validPeersField(address) {
		return nil
	}
	return apperr.New(apperr.InvalidArgument, "peers_address must be at most 1024 bytes and contain no control characters")
}

func validateDirectoryPair(directory, project string) error {
	if directory == "" && project == "" {
		return nil
	}
	if directory == "" {
		return apperr.New(apperr.InvalidArgument, "directory and project must be given together; directory is missing")
	}
	if project == "" {
		return apperr.New(apperr.InvalidArgument, "directory and project must be given together; project is missing")
	}
	return nil
}

func (s *service) buildClaim(ctx context.Context, directory, project string, takeover bool, peersAddress string) (claim, error) {
	c := claim{
		Key:          callFrom(ctx).key(),
		Takeover:     takeover,
		PeersAddress: peersAddress,
	}
	if directory == "" && project == "" {
		return c, nil
	}
	clone, located, err := s.ext.Locate(ctx, directory)
	if err != nil {
		return claim{}, err
	}
	if !strings.EqualFold(located, project) {
		return claim{}, apperr.New(apperr.ProjectMismatch, "directory belongs to project %s, but the project parameter is %s", located, project)
	}
	c.Directory = directory
	c.Clone = clone
	c.Project = located
	return c, nil
}

func validateRegisterRequest(in sessionRegisterRequest) error {
	if in.Name == "" {
		return apperr.New(apperr.InvalidArgument, "name cannot be empty")
	}
	if err := validateDirectoryPair(in.Directory, in.Project); err != nil {
		return err
	}
	return validatePeersAddress(in.PeersAddress)
}

func validateRenameRequest(in sessionRenameRequest) error {
	if in.To == "" {
		return apperr.New(apperr.InvalidArgument, "to cannot be empty")
	}
	if in.From == "" {
		if in.Directory != "" || in.Project != "" {
			return apperr.New(apperr.InvalidArgument, "set directory and project only with from")
		}
		if in.Takeover {
			return apperr.New(apperr.InvalidArgument, "set takeover only with from")
		}
	}
	if err := validateDirectoryPair(in.Directory, in.Project); err != nil {
		return err
	}
	return validatePeersAddress(in.PeersAddress)
}

func sessionResponseFrom(result claimed, peersTopic string) sessionResponse {
	out := sessionResponse{Name: result.Session.Name}
	if result.Project.Name != "" {
		project := result.Project.Name
		out.Project = &project
	}
	if result.Session.Directory != "" {
		directory := result.Session.Directory
		out.Directory = &directory
	}
	if peersTopic != "" && validPeersField(peersTopic) {
		topic := peersTopic
		out.PeersTopic = &topic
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
	c, err := s.buildClaim(ctx, in.Directory, in.Project, in.Takeover, in.PeersAddress)
	if err != nil {
		return sessionResponse{}, err
	}
	result, err := s.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
		return s.register(tx, in.Name, c)
	})
	if err != nil {
		return sessionResponse{}, err
	}
	topic := s.peersTopic()
	callFrom(ctx).noteSession(result.Session.Name, result.Project.Name)
	return sessionResponseFrom(result, topic), nil
}

func (s *service) handleRename(ctx context.Context, in sessionRenameRequest) (sessionResponse, error) {
	if callFrom(ctx).key() == "" {
		return sessionResponse{}, errNoKey()
	}
	if err := validateRenameRequest(in); err != nil {
		return sessionResponse{}, err
	}
	c, err := s.buildClaim(ctx, in.Directory, in.Project, in.Takeover, in.PeersAddress)
	if err != nil {
		return sessionResponse{}, err
	}
	result, err := s.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
		return s.rename(tx, in.To, in.From, c)
	})
	if err != nil {
		return sessionResponse{}, err
	}
	topic := s.peersTopic()
	callFrom(ctx).noteSession(result.Session.Name, result.Project.Name)
	return sessionResponseFrom(result, topic), nil
}
