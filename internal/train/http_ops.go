package train

import (
	"context"
	"strings"
)

func decodeTargetPath(raw string) string {
	return strings.ReplaceAll(raw, "~", "/")
}

type httpOperations struct {
	handler operationHandler
}

func newHTTPOperations(resolver projectResolver) httpOperations {
	return httpOperations{handler: newOperationHandler(resolver)}
}

func (o httpOperations) status(ctx context.Context, in StatusRequest) (StatusResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (StatusResponse, error) {
		return svc.Status(ctx, in)
	})
}

func (o httpOperations) submit(ctx context.Context, in SubmitRequest) (SubmitResponse, error) {
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (SubmitResponse, error) {
		return svc.Submit(ctx, in)
	})
}

func (o httpOperations) cancel(ctx context.Context, in CancelRequest) (CancelResponse, error) {
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (CancelResponse, error) {
		return svc.Cancel(ctx, in)
	})
}

func (o httpOperations) retry(ctx context.Context, in RetryRequest) (RetryResponse, error) {
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (RetryResponse, error) {
		return svc.Retry(ctx, in)
	})
}

func (o httpOperations) accept(ctx context.Context, in AcceptRequest) (AcceptResponse, error) {
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (AcceptResponse, error) {
		return svc.Accept(ctx, in)
	})
}

func (o httpOperations) segment(ctx context.Context, in SegmentRequest) (SegmentResponse, error) {
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (SegmentResponse, error) {
		return svc.Segment(ctx, in)
	})
}

func (o httpOperations) report(ctx context.Context, in ReportRequest) (ReportResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (ReportResponse, error) {
		return svc.Report(ctx, in)
	})
}

func (o httpOperations) sync(ctx context.Context, in SyncRequest) (SyncResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (SyncResponse, error) {
		return svc.Sync(ctx, in)
	})
}

func (o httpOperations) pause(ctx context.Context, in PauseRequest) (PauseResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedServiceShared(ctx, o.handler, project, func(svc *Service) (PauseResponse, error) {
		return svc.Pause(ctx, in)
	})
}

func (o httpOperations) resume(ctx context.Context, in ResumeRequest) (ResumeResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedServiceShared(ctx, o.handler, project, func(svc *Service) (ResumeResponse, error) {
		return svc.Resume(ctx, in)
	})
}

func (o httpOperations) claim(ctx context.Context, in ClaimRequest) (ClaimResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (ClaimResponse, error) {
		return svc.Claim(ctx, in)
	})
}

func (o httpOperations) release(ctx context.Context, in ReleaseRequest) (ReleaseResponse, error) {
	in.Target = decodeTargetPath(in.Target)
	project := in.Project
	in.Project = ""
	return withResolvedService(ctx, o.handler, project, func(svc *Service) (ReleaseResponse, error) {
		return svc.Release(ctx, in)
	})
}

func (o httpOperations) config(ctx context.Context, in ConfigRequest) (ConfigResponse, error) {
	return withResolvedService(ctx, o.handler, in.Project, func(svc *Service) (ConfigResponse, error) {
		return svc.Config(ctx)
	})
}
