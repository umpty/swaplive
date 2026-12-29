package control

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/umpty/swaplive/internal/deploy"
)

const (
	hintLocal     = "swaplive"
	subAddWord    = "add"
	subRemoveWord = "remove"
)

func (s *Server) run(ctx context.Context, request Request, body io.Reader, session *session) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	engine := s.Engine

	switch request.Cmd {
	case CmdDeploy:
		return wrap(engine.Deploy(ctx, request.App, deploy.Request{Rev: request.Rev, Subject: request.Subject, Tar: body, Hint: requestHint(request), Confirm: true}, session))
	case CmdBack:
		return wrap(engine.Back(ctx, request.App, request.N, request.Anyway, requestHint(request), session))
	case CmdReleases:
		out, err := engine.Releases(request.App, request.JSON) //nolint:contextcheck // the context of the request is kept in the change

		return reply(session, out, err)
	case CmdLogs:
		out, err := engine.Logs(ctx, request.App, request.N)

		return reply(session, out, err)
	case CmdStatus:
		out, err := engine.Status(request.App) //nolint:contextcheck // the context of the request is kept in the change

		return reply(session, out, err)
	case CmdEnv:
		return s.env(ctx, request, session)
	case CmdApps:
		return s.apps(ctx, request, session)
	default:
		return &deploy.UserError{Msg: fmt.Sprintf("unknown command %q", request.Cmd)}
	}
}

func requestHint(request Request) string { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	return validHint(request.Hint)
}

func reply(session *session, out string, err error) error {
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	session.events.send(Event{T: EventOut, S: out})

	return nil
}

func (s *Server) env(ctx context.Context, request Request, session *session) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	switch request.Sub {
	case "list":
		keys, err := s.Engine.ListSettings(request.App)
		if err != nil {
			return fmt.Errorf("%w", err)
		}

		var out strings.Builder
		for _, key := range keys {
			out.WriteString(key + "\n")
		}

		return reply(session, out.String(), nil)
	case "set":
		if request.Value == nil {
			return &deploy.UserError{Msg: "env set needs a value on standard input"}
		}

		return wrap(s.Engine.Change(ctx, request.App, request.Key, request.Value, requestHint(request), session))
	case "unset":
		return wrap(s.Engine.Change(ctx, request.App, request.Key, nil, requestHint(request), session))
	default:
		return &deploy.UserError{Msg: "env takes list, set or unset"}
	}
}

func (s *Server) apps(ctx context.Context, request Request, session *session) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	if request.Remote && (request.Sub == subAddWord || request.Sub == subRemoveWord || request.Sub == "domain") {
		return &deploy.UserError{Msg: "adding and removing apps is done as root on the server: swaplive apps " + request.Sub + " ..."}
	}

	switch request.Sub {
	case "", "list":
		out, err := s.Engine.ListApps() //nolint:contextcheck // the context of the request is kept in the change

		return reply(session, out, err)
	case "add":
		return wrap(s.Engine.AddApp(ctx, request.App, request.Domains, request.Branch, session))
	case "domain":
		return wrap(s.Engine.SetDomains(request.App, request.Domains, session))
	case "remove":
		return wrap(s.Engine.RemoveApp(ctx, request.App, request.Key, session, request.Delete))
	default:
		return &deploy.UserError{Msg: "apps takes list, add or remove"}
	}
}

func wrap(err error) error {
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	return nil
}
