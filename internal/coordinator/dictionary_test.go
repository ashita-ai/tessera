package coordinator_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestDictionaryReviewExemptsNamedProperties(t *testing.T) {
	const spec = `openapi: 3.1.0
paths:
  /quotes:
    get:
      responses:
        '200':
          content:
            application/json:
              schema:
                type: array
                items:
                  type: object
                  properties:
                    metadata: {type: object}
                  additionalProperties:
                    type: object
                    properties:
                      currency: {type: string}
                    additionalProperties: {type: string}
`
	for name, url := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, url)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			service := func() string {
				s := &domain.Service{Name: uuid.NewString()}
				requireOK(t, st.CreateService(ctx, s))
				return s.ID
			}
			producer := service()
			_, err = c.Publish(ctx, submission(producer, spec))
			requireOK(t, err)
			declare := func(id string, fields ...string) {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: id, OperationKey: "GET /quotes",
					Source: domain.SourceDeclared, UsedFields: fields,
				}))
			}
			fixed := service()
			declare(fixed, "metadata.us", "eu.currency", "*.currency")
			update := submission(producer, strings.Replace(spec, "additionalProperties: {type: string}", "additionalProperties: {type: integer}", 1))
			check, err := c.Check(ctx, update)
			requireOK(t, err)
			if len(check.AffectedServices) != 0 {
				t.Fatalf("explicit fields incorrectly used dictionary rules: %+v", check.AffectedServices)
			}

			// Dynamic, parent, unknown and wildcard projections still need review.
			for _, fields := range [][]string{{"eu.usd"}, {"eu"}, nil, {"*.*"}, {"eu.Currency"}} {
				declare(service(), fields...)
			}
			res, err := c.Publish(ctx, update)
			requireOK(t, err)
			if res.ChangeSet == nil || len(res.AffectedServices) != 5 {
				t.Fatalf("unexpected review: %+v", res)
			}
			review, err := c.GetReview(ctx, res.ChangeSet.ID)
			requireOK(t, err)
			if review.Conflict != nil {
				t.Fatalf("lost exclusions after loading review: %+v", review.Conflict)
			}
			declare(fixed, "eu.currency", "eu.usd")
			review, err = c.GetReview(ctx, res.ChangeSet.ID)
			requireOK(t, err)
			if review.Conflict == nil || review.Conflict.Code != "CHANGESET_IMPACT_CHANGED" {
				t.Fatal("new reader of dynamic values was not detected")
			}
		})
	}
}
