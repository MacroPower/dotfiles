package launch

import "slices"

// DefaultRole is the role whose model the agents of every other role run
// on, when their role has no model of its own.
const DefaultRole = "default"

// RoleModels returns the model of each role that has one. held maps the
// roles of the config of a run to their models, and it can hold
// [DefaultRole]. The agents of a role that the result leaves out follow
// the session model.
func RoleModels(held map[string]string, roles []string) map[string]string {
	found := map[string]string{}

	for _, role := range slices.Sorted(slices.Values(roles)) {
		model := held[role]
		if model == "" {
			model = held[DefaultRole]
		}

		if model != "" {
			found[role] = model
		}
	}

	return found
}

// StopRecord is a usage limit or an expired login that stopped an agent,
// as the state of a run holds it.
type StopRecord struct {
	Text  string `json:"text"`
	Model string `json:"model"`
}

// Stops holds the causes that stop the launches of a run. The state of a
// run embeds it, and the names of its fields are the causes.
type Stops struct {
	ExpiredLogin *StopRecord `json:"expiredLogin,omitempty"`
	UsageLimit   *StopRecord `json:"usageLimit,omitempty"`
}

// Record records the cause of a stop.
func (s *Stops) Record(stop *Stop) {
	cause := &StopRecord{Text: stop.Text, Model: stop.Model}

	if stop.Cause == CauseExpiredLogin {
		s.ExpiredLogin = cause
	} else {
		s.UsageLimit = cause
	}
}

// Action returns the action while a usage limit or an expired login stops
// the launches of the run, or an empty text. The check of a usage limit
// needs a login, so the login comes first. program is the start of each
// command, and reference is the file that gives the steps.
func (s *Stops) Action(program, reference string) string {
	steps := reference + " gives the steps."

	if login := s.ExpiredLogin; login != nil {
		return "Do not start an agent, because an expired login stopped an agent with the error `" + login.Text +
			"`. When the user has not signed in since that error, ask the user to run `/login`, and end the turn." +
			" After the user signs in, run `" + program + " next --signed-in`, and take its action. " + steps
	}

	limit := s.UsageLimit
	if limit == nil {
		return ""
	}

	model := ""
	if limit.Model != "" {
		model = " on the model " + limit.Model
	}

	return "Do not start an agent, because a usage limit stopped an agent with the error `" + limit.Text +
		"`. Tell the user. After the limit resets, start one agent" + model + " that uses no tool and replies `ok`." +
		" When it replies, run `" + program + " next --usage-reset`, and take its action. When the limit stops the" +
		" agent as well, wait and check again. " + steps
}
