package train

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

// Segment returns one merge segment of this service's project by id,
// regardless of whether it is still open or has ended. It reads the segment
// record and stored failure evidence in one read-only transaction, does not go
// through the target actor and performs no GitHub call.
func (s *Service) Segment(ctx context.Context, in SegmentRequest) (SegmentResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return SegmentResponse{}, newInternalProblem(nil, errors.New("train: service is nil"))
	}
	if in.ID <= 0 {
		return SegmentResponse{}, newInvalidRequestProblem("segment id must be a positive integer", nil)
	}
	if s.db == nil || s.store == nil {
		return SegmentResponse{}, newInternalProblem(s, errors.New("train: database is not configured"))
	}
	repo := s.repoKey()
	source := &serviceStatusSource{svc: s}
	var response SegmentResponse
	err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		seg, found, err := s.store.segmentByID(tx, repo, in.ID)
		if err != nil {
			return err
		}
		if !found {
			return newNotFoundProblem("segment not found", "segment does not exist in this project or was cleaned up by history retention")
		}
		failed := seg.FailedAt != nil
		response = SegmentResponse{
			SegmentID:       seg.ID,
			Target:          seg.Target,
			Branch:          seg.Branch,
			Base:            seg.Base,
			Head:            seg.Head,
			Tag:             seg.Tag,
			State:           seg.State,
			AcceptedFailure: seg.AcceptedFailure,
			Failed:          failed,
		}
		switch seg.State {
		case "landed":
			if seg.Ended != nil {
				landedAt := seg.Ended.UTC()
				response.LandedAt = &landedAt
			}
		case "voided":
			at := time.Time{}
			if seg.VoidedAt != nil {
				at = seg.VoidedAt.UTC()
			} else if seg.Ended != nil {
				at = seg.Ended.UTC()
			}
			response.Voided = &SegmentVoided{
				Reason:       seg.VoidReason,
				ReasonDetail: seg.VoidReasonDetail,
				At:           at,
			}
		}
		if failed {
			failure, err := source.segmentFailure(tx, seg)
			if err != nil {
				return err
			}
			if !segmentFailureEmpty(failure) {
				response.Failure = failure
			}
		}
		return nil
	})
	if err != nil {
		return SegmentResponse{}, readProblemFromError(s, ctx, "reading segment", err)
	}
	return response, nil
}

// segmentFailureEmpty reports whether stored failure evidence carries nothing
// to show, in which case the failure field is omitted.
func segmentFailureEmpty(failure *FailureEvidence) bool {
	if failure == nil {
		return true
	}
	return len(failure.Checks) == 0 && len(failure.DiffFiles) == 0 &&
		failure.DiffFileCount == 0 && failure.Attempts == 0
}
