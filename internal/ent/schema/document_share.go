package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// DocumentShare is a link-only public share of one document (a contract, an uploaded employee
// document or a document template). Only the SHA-256 of the random token is stored; the raw token
// is returned once at creation. A link stops working once revoked or past expires_at.
type DocumentShare struct {
	ent.Schema
}

func (DocumentShare) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Immutable().Comment("Owning tenant (auth_tenant.id)"),
		field.String("target_type").Immutable().Comment("contract | employee_document | document_template"),
		field.String("target_id").Immutable().Comment("Employee id for a contract, document id, or template key"),
		field.UUID("employee_id", uuid.UUID{}).Optional().Nillable().Immutable().Comment("Employee the document belongs to or is rendered for"),
		field.JSON("params", map[string]string{}).Optional().Comment("Render options, such as the contract type and role"),
		field.String("token_hash").Immutable().Sensitive().Comment("hex SHA-256 of the share token"),
		field.Strings("allowed_formats").Optional().Comment("html | pdf | docx"),
		field.Time("expires_at").Optional().Nillable(),
		field.Time("revoked_at").Optional().Nillable(),
		field.UUID("created_by", uuid.UUID{}).Optional().Nillable().Immutable(),
		field.Int("access_count").Default(0),
		field.Time("last_accessed_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (DocumentShare) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("token_hash").Unique(),
		index.Fields("tenant_id", "target_type", "target_id"),
	}
}
