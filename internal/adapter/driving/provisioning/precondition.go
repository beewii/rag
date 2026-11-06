package provisioning

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

var errInvalidPrecondition = errors.New("invalid If-Match")

func parseWriteCondition(values []string) (*domain.WriteCondition, error) {
	if len(values) == 0 {
		return nil, nil
	}
	input := strings.Trim(strings.Join(values, ","), " \t")
	condition := &domain.WriteCondition{}
	if input == "*" {
		condition.Any = true
		return condition, nil
	}
	tags := 0
	for input != "" {
		// HTTP list recipients ignore empty list members. A quoted comma is data.
		input = strings.TrimLeft(input, " \t,")
		if input == "" {
			break
		}
		input = strings.TrimPrefix(input, "W/")
		if input == "" || input[0] != '"' {
			return nil, errInvalidPrecondition
		}
		input = input[1:]
		end := strings.IndexByte(input, '"')
		if end < 0 {
			return nil, errInvalidPrecondition
		}
		tag := input[:end]
		for i := range len(tag) {
			if tag[i] != 0x21 && !(tag[i] >= 0x23 && tag[i] <= 0x7e) && tag[i] < 0x80 {
				return nil, errInvalidPrecondition
			}
		}
		tags++
		if strings.HasPrefix(tag, "u-") {
			if micros, err := strconv.ParseInt(tag[2:], 10, 64); err == nil && "u-"+strconv.FormatInt(micros, 10) == tag {
				condition.UpdatedAtMicros = append(condition.UpdatedAtMicros, micros)
			}
		}
		input = strings.TrimLeft(input[end+1:], " \t")
		if input != "" && input[0] != ',' {
			return nil, errInvalidPrecondition
		}
	}
	if tags == 0 {
		return nil, errInvalidPrecondition
	}
	return condition, nil
}

func readWriteCondition(w http.ResponseWriter, r *http.Request) (*domain.WriteCondition, bool) {
	condition, err := parseWriteCondition(r.Header.Values("If-Match"))
	if err != nil {
		writeError(w, 400, "invalid_precondition", "The If-Match condition is invalid.")
		return nil, false
	}
	return condition, true
}
