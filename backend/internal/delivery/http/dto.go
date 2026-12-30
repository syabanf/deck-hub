package http

import (
	"time"

	"github.com/wit/wit-backend/internal/domain"
	"github.com/wit/wit-backend/internal/usecase"
)

// ----- User DTOs -----

// userResponse is the public representation of a user. It deliberately omits
// PasswordHash so the bcrypt hash can never leak into a response.
type userResponse struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	Status string `json:"status"`
	// Absent while an address is unproven. Lets the admin list show who is
	// still pending without a second request.
	EmailVerifiedAt *time.Time `json:"emailVerifiedAt,omitempty"`
	// Absent until the account first signs in, or is first used.
	LastLoginAt *time.Time `json:"lastLoginAt,omitempty"`
	LastSeenAt  *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

func toUserResponse(u *domain.User) userResponse {
	return userResponse{
		ID:              u.ID.String(),
		Name:            u.Name,
		Email:           u.Email,
		Role:            string(u.Role),
		Status:          string(u.Status),
		EmailVerifiedAt: u.EmailVerifiedAt,
		LastLoginAt:     u.LastLoginAt,
		LastSeenAt:      u.LastSeenAt,
		CreatedAt:       u.CreatedAt,
		UpdatedAt:       u.UpdatedAt,
	}
}

func toUserResponses(users []*domain.User) []userResponse {
	out := make([]userResponse, 0, len(users))
	for _, u := range users {
		out = append(out, toUserResponse(u))
	}
	return out
}

type createUserRequest struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
	Status   string `json:"status"`
}

// updateUserRequest uses pointers so omitted fields are distinguishable from
// zero values and left unchanged.
type updateUserRequest struct {
	Name     *string `json:"name"`
	Email    *string `json:"email"`
	Password *string `json:"password"`
	Role     *string `json:"role"`
	Status   *string `json:"status"`
}

// ----- Auth DTOs -----

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginResponse struct {
	Token string       `json:"token"`
	User  userResponse `json:"user"`
}

// ----- Deck DTOs -----

type deckSourceDTO struct {
	Type  string `json:"type"`
	Value string `json:"value"`

	// FileURL is Value as a link that opens, when Value is an uploaded file.
	// Kept beside it rather than in its place: Value is what gets edited and
	// written back, and a signature saved into the row would expire there.
	// Ignored on input.
	FileURL string `json:"fileUrl,omitempty"`
}

type deckResponse struct {
	ID    string `json:"id"`
	Title string `json:"title"`

	// The readable share link, when the deck has one. Omitted rather than
	// empty so a client can tell "no slug" from "" without a special case.
	Slug string `json:"slug,omitempty"`

	Subtitle    string        `json:"subtitle"`
	Author      string        `json:"author"`
	Year        int           `json:"year"`
	Category    string        `json:"category"`
	Industry    string        `json:"industry"`
	Tags        []string      `json:"tags"`
	Source      deckSourceDTO `json:"source"`
	Description string        `json:"description"`
	CoverImage  string        `json:"coverImage"`
	// CoverURL is CoverImage as a link that opens. See deckSourceDTO.FileURL.
	CoverURL string `json:"coverUrl,omitempty"`
	// Photos of a 'photos' deck, in order. Absent for every other type
	// rather than an empty array, so a client can tell "no gallery here"
	// from "a gallery somebody emptied".
	Images    []deckImageDTO `json:"images,omitempty"`
	Featured  bool           `json:"featured"`
	ViewCount int            `json:"viewCount"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
}

// deckImageDTO is one photo as the API returns it.
type deckImageDTO struct {
	ID   string `json:"id"`
	URL  string `json:"url"`
	Name string `json:"name"`
	// FileURL is URL as a link that opens. See deckSourceDTO.FileURL.
	FileURL string `json:"fileUrl,omitempty"`
}

// deckImageInputDTO is one photo as a client sends it: where the upload landed,
// and what the file was called before it was given a UUID for a name.
type deckImageInputDTO struct {
	URL  string `json:"url"`
	Name string `json:"name"`
}

func toDeckImages(in []domain.DeckImage, files *FileSigner) []deckImageDTO {
	if len(in) == 0 {
		return nil
	}
	out := make([]deckImageDTO, 0, len(in))
	for _, img := range in {
		out = append(out, deckImageDTO{ID: img.ID.String(), URL: img.URL, Name: img.Name, FileURL: files.Sign(img.URL)})
	}
	return out
}

func toImageInputs(in []deckImageInputDTO) []usecase.DeckImageInput {
	out := make([]usecase.DeckImageInput, 0, len(in))
	for _, img := range in {
		out = append(out, usecase.DeckImageInput{URL: img.URL, Name: img.Name})
	}
	return out
}

func toDeckResponse(d *domain.Deck, files *FileSigner) deckResponse {
	tags := d.Tags
	if tags == nil {
		tags = []string{}
	}
	return deckResponse{
		ID:          d.ID.String(),
		Title:       d.Title,
		Slug:        d.Slug,
		Subtitle:    d.Subtitle,
		Author:      d.Author,
		Year:        d.Year,
		Category:    d.Category,
		Industry:    d.Industry,
		Tags:        tags,
		Source:      deckSourceDTO{Type: d.Source.Type, Value: d.Source.Value, FileURL: files.Sign(d.Source.Value)},
		Description: d.Description,
		CoverImage:  d.CoverImage,
		CoverURL:    files.Sign(d.CoverImage),
		Images:      toDeckImages(d.Images, files),
		Featured:    d.Featured,
		ViewCount:   d.ViewCount,
		CreatedAt:   d.CreatedAt,
		UpdatedAt:   d.UpdatedAt,
	}
}

func toDeckResponses(decks []*domain.Deck, files *FileSigner) []deckResponse {
	out := make([]deckResponse, 0, len(decks))
	for _, d := range decks {
		out = append(out, toDeckResponse(d, files))
	}
	return out
}

type createDeckRequest struct {
	Title       string              `json:"title"`
	Slug        string              `json:"slug"`
	Subtitle    string              `json:"subtitle"`
	Author      string              `json:"author"`
	Year        int                 `json:"year"`
	Category    string              `json:"category"`
	Industry    string              `json:"industry"`
	Tags        []string            `json:"tags"`
	Source      deckSourceDTO       `json:"source"`
	Description string              `json:"description"`
	CoverImage  string              `json:"coverImage"`
	Images      []deckImageInputDTO `json:"images"`
	Featured    bool                `json:"featured"`
}

// updateDeckRequest uses pointers for partial updates.
type updateDeckRequest struct {
	Title       *string              `json:"title"`
	Slug        *string              `json:"slug"`
	Subtitle    *string              `json:"subtitle"`
	Author      *string              `json:"author"`
	Year        *int                 `json:"year"`
	Category    *string              `json:"category"`
	Industry    *string              `json:"industry"`
	Tags        *[]string            `json:"tags"`
	Source      *deckSourceDTO       `json:"source"`
	Description *string              `json:"description"`
	CoverImage  *string              `json:"coverImage"`
	Images      *[]deckImageInputDTO `json:"images"`
	Featured    *bool                `json:"featured"`
}

// ----- taxonomy -----

// termResponse is one entry in a master list. deckCount rides along because
// every screen that shows these also needs to know what is safe to remove.
type termResponse struct {
	Kind        string `json:"kind"`
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
	SortOrder   int    `json:"sortOrder"`
	Active      bool   `json:"active"`
	Accent      string `json:"accent"`
	Secondary   string `json:"secondary"`
	DeckCount   int    `json:"deckCount"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

func toTermResponse(t *domain.TaxonomyTerm) termResponse {
	return termResponse{
		Kind:        string(t.Kind),
		Slug:        t.Slug,
		Title:       t.Title,
		Description: t.Description,
		SortOrder:   t.SortOrder,
		Active:      t.Active,
		Accent:      t.Accent,
		Secondary:   t.Secondary,
		DeckCount:   t.DeckCount,
		CreatedAt:   t.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt:   t.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func toTermResponses(terms []*domain.TaxonomyTerm) []termResponse {
	out := make([]termResponse, 0, len(terms))
	for _, t := range terms {
		out = append(out, toTermResponse(t))
	}
	return out
}

// createTermRequest carries the slug because it is chosen once, on create.
type createTermRequest struct {
	Slug        string  `json:"slug"`
	Title       string  `json:"title"`
	Description *string `json:"description"`
	SortOrder   *int    `json:"sortOrder"`
	Active      *bool   `json:"active"`
	Accent      *string `json:"accent"`
	Secondary   *string `json:"secondary"`
}

// updateTermRequest has no slug: renaming it would orphan every deck storing
// the old value. Everything else is a pointer, so an omitted field is left
// alone and a zero one is applied — sortOrder 0 and an empty colour are both
// edits somebody meant to make.
type updateTermRequest struct {
	Title       string  `json:"title"`
	Description *string `json:"description"`
	SortOrder   *int    `json:"sortOrder"`
	Active      *bool   `json:"active"`
	Accent      *string `json:"accent"`
	Secondary   *string `json:"secondary"`
}

// ----- me -----

// meResponse is the signed-in account plus what a profile page reports about
// it. Embedded rather than duplicated, so the two never drift.
type meResponse struct {
	userResponse
	DeckCount int `json:"deckCount"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

// ----- demos -----

// demoResponse carries the password in clear. That is the point of the
// feature — it is copied into somebody else's login form — and it is why
// reading a demo requires an account.
type demoResponse struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Category    string    `json:"category"`
	Environment string    `json:"environment"`
	Status      string    `json:"status"`
	Audience    string    `json:"audience"`
	URL         string    `json:"url"`
	Username    string    `json:"username"`
	Password    string    `json:"password"`
	Notes       string    `json:"notes"`
	SortOrder   int       `json:"sortOrder"`
	Active      bool      `json:"active"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func toDemoResponse(d *domain.Demo) demoResponse {
	return demoResponse{
		ID:          d.ID.String(),
		Name:        d.Name,
		Category:    d.Category,
		Environment: d.Environment,
		Status:      d.Status,
		Audience:    d.Audience,
		URL:         d.URL,
		Username:    d.Username,
		Password:    d.Password,
		Notes:       d.Notes,
		SortOrder:   d.SortOrder,
		Active:      d.Active,
		CreatedAt:   d.CreatedAt,
		UpdatedAt:   d.UpdatedAt,
	}
}

func toDemoResponses(demos []*domain.Demo) []demoResponse {
	out := make([]demoResponse, 0, len(demos))
	for _, d := range demos {
		out = append(out, toDemoResponse(d))
	}
	return out
}

type createDemoRequest struct {
	Name        string `json:"name"`
	Category    string `json:"category"`
	Environment string `json:"environment"`
	Status      string `json:"status"`
	Audience    string `json:"audience"`
	URL         string `json:"url"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Notes       string `json:"notes"`
	SortOrder   int    `json:"sortOrder"`
	Active      *bool  `json:"active"`
}

// updateDemoRequest is partial; an omitted field keeps its value.
type updateDemoRequest struct {
	Name        *string `json:"name"`
	Category    *string `json:"category"`
	Environment *string `json:"environment"`
	Status      *string `json:"status"`
	Audience    *string `json:"audience"`
	URL         *string `json:"url"`
	Username    *string `json:"username"`
	Password    *string `json:"password"`
	Notes       *string `json:"notes"`
	SortOrder   *int    `json:"sortOrder"`
	Active      *bool   `json:"active"`
}
