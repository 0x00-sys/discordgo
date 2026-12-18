package discordgo

import (
	"encoding/json"
	"fmt"
)

// ComponentType is type of component.
type ComponentType uint

// MessageComponent types.
const (
	ActionsRowComponent            ComponentType = 1
	ButtonComponent                ComponentType = 2
	SelectMenuComponent            ComponentType = 3
	TextInputComponent             ComponentType = 4
	UserSelectMenuComponent        ComponentType = 5
	RoleSelectMenuComponent        ComponentType = 6
	MentionableSelectMenuComponent ComponentType = 7
	ChannelSelectMenuComponent     ComponentType = 8
	SectionComponent               ComponentType = 9
	TextDisplayComponent           ComponentType = 10
	ThumbnailComponent             ComponentType = 11
	MediaGalleryComponent          ComponentType = 12
	FileComponentType              ComponentType = 13
	SeparatorComponent             ComponentType = 14
	ContainerComponent             ComponentType = 17
	LabelComponent                 ComponentType = 18
	FileUploadComponent            ComponentType = 19
	RadioGroupComponent            ComponentType = 21
	CheckboxGroupComponent         ComponentType = 22
	CheckboxComponent              ComponentType = 23
	CollapsibleComponent           ComponentType = 24
	OverflowMenuComponent          ComponentType = 25
	MenuActionItemComponent        ComponentType = 26
	ColorPickerComponent           ComponentType = 28
)

// MessageComponent is a base interface for all message components.
type MessageComponent interface {
	json.Marshaler
	Type() ComponentType
}

type unmarshalableMessageComponent struct {
	MessageComponent
}

type unknownMessageComponent struct {
	ComponentType ComponentType
	RawData       json.RawMessage
}

func (c unknownMessageComponent) Type() ComponentType {
	return c.ComponentType
}

func (c unknownMessageComponent) MarshalJSON() ([]byte, error) {
	if c.RawData != nil {
		return c.RawData, nil
	}

	return Marshal(struct {
		Type ComponentType `json:"type"`
	}{
		Type: c.Type(),
	})
}

// UnmarshalJSON is a helper function to unmarshal MessageComponent object.
func (umc *unmarshalableMessageComponent) UnmarshalJSON(src []byte) error {
	var v struct {
		Type ComponentType `json:"type"`
	}
	err := json.Unmarshal(src, &v)
	if err != nil {
		return err
	}

	switch v.Type {
	case ActionsRowComponent:
		umc.MessageComponent = &ActionsRow{}
	case ButtonComponent:
		umc.MessageComponent = &Button{}
	case SelectMenuComponent, ChannelSelectMenuComponent, UserSelectMenuComponent,
		RoleSelectMenuComponent, MentionableSelectMenuComponent:
		umc.MessageComponent = &SelectMenu{}
	case TextInputComponent:
		umc.MessageComponent = &TextInput{}
	case SectionComponent:
		umc.MessageComponent = &Section{}
	case TextDisplayComponent:
		umc.MessageComponent = &TextDisplay{}
	case ThumbnailComponent:
		umc.MessageComponent = &Thumbnail{}
	case MediaGalleryComponent:
		umc.MessageComponent = &MediaGallery{}
	case FileComponentType:
		umc.MessageComponent = &FileComponent{}
	case SeparatorComponent:
		umc.MessageComponent = &Separator{}
	case ContainerComponent:
		umc.MessageComponent = &Container{}
	case LabelComponent:
		umc.MessageComponent = &Label{}
	case FileUploadComponent:
		umc.MessageComponent = &FileUpload{}
	case RadioGroupComponent:
		umc.MessageComponent = &RadioGroup{}
	case CheckboxGroupComponent:
		umc.MessageComponent = &CheckboxGroup{}
	case CheckboxComponent:
		umc.MessageComponent = &Checkbox{}
	case CollapsibleComponent:
		umc.MessageComponent = &Collapsible{}
	case OverflowMenuComponent:
		umc.MessageComponent = &OverflowMenu{}
	case MenuActionItemComponent:
		umc.MessageComponent = &MenuActionItem{}
	case ColorPickerComponent:
		umc.MessageComponent = &ColorPicker{}
	default:
		umc.MessageComponent = unknownMessageComponent{
			ComponentType: v.Type,
			RawData:       append(json.RawMessage(nil), src...),
		}
		return nil
	}
	return json.Unmarshal(src, umc.MessageComponent)
}

// MessageComponentFromJSON is a helper function for unmarshaling message components
func MessageComponentFromJSON(b []byte) (MessageComponent, error) {
	var u unmarshalableMessageComponent
	err := u.UnmarshalJSON(b)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal into MessageComponent: %w", err)
	}
	return u.MessageComponent, nil
}

// ActionsRow is a top-level container component for displaying a row of interactive components.
type ActionsRow struct {
	// Can contain Button, OverflowMenu, SelectMenu and TextInput.
	// NOTE: maximum of 5.
	Components []MessageComponent `json:"components"`
	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`
}

// MarshalJSON is a method for marshaling ActionsRow to a JSON object.
func (r ActionsRow) MarshalJSON() ([]byte, error) {
	type actionsRow ActionsRow

	return Marshal(struct {
		actionsRow
		Type ComponentType `json:"type"`
	}{
		actionsRow: actionsRow(r),
		Type:       r.Type(),
	})
}

// UnmarshalJSON is a helper function to unmarshal Actions Row.
func (r *ActionsRow) UnmarshalJSON(data []byte) error {
	type actionsRow ActionsRow
	var v struct {
		actionsRow
		RawComponents []unmarshalableMessageComponent `json:"components"`
	}
	err := json.Unmarshal(data, &v)
	if err != nil {
		return err
	}
	*r = ActionsRow(v.actionsRow)

	r.Components = make([]MessageComponent, len(v.RawComponents))
	for i, v := range v.RawComponents {
		r.Components[i] = v.MessageComponent
	}

	return err
}

// Type is a method to get the type of a component.
func (r ActionsRow) Type() ComponentType {
	return ActionsRowComponent
}

// ButtonStyle is style of button.
type ButtonStyle uint

// Button styles.
const (
	// PrimaryButton is a button with blurple color.
	PrimaryButton ButtonStyle = 1
	// SecondaryButton is a button with grey color.
	SecondaryButton ButtonStyle = 2
	// SuccessButton is a button with green color.
	SuccessButton ButtonStyle = 3
	// DangerButton is a button with red color.
	DangerButton ButtonStyle = 4
	// LinkButton is a special type of button which navigates to a URL. Has grey color.
	LinkButton ButtonStyle = 5
	// PremiumButton is a special type of button with a blurple color that links to a SKU.
	PremiumButton ButtonStyle = 6
)

// ComponentEmoji represents button emoji, if it does have one.
type ComponentEmoji struct {
	Name     string `json:"name,omitempty"`
	ID       string `json:"id,omitempty"`
	Animated bool   `json:"animated,omitempty"`
}

// Button represents button component.
type Button struct {
	Label    string          `json:"label"`
	Style    ButtonStyle     `json:"style"`
	Disabled bool            `json:"disabled"`
	Emoji    *ComponentEmoji `json:"emoji,omitempty"`

	// NOTE: Only button with LinkButton style can have link. Also, URL is mutually exclusive with CustomID.
	URL      string `json:"url,omitempty"`
	CustomID string `json:"custom_id,omitempty"`
	// Identifier for a purchasable SKU. Only available when using premium-style buttons.
	SKUID string `json:"sku_id,omitempty"`
	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`
}

// MarshalJSON is a method for marshaling Button to a JSON object.
func (b Button) MarshalJSON() ([]byte, error) {
	type button Button

	if b.Style == 0 {
		b.Style = PrimaryButton
	}

	return Marshal(struct {
		button
		Type ComponentType `json:"type"`
	}{
		button: button(b),
		Type:   b.Type(),
	})
}

// Type is a method to get the type of a component.
func (Button) Type() ComponentType {
	return ButtonComponent
}

// SelectMenuOption represents an option for a select menu.
type SelectMenuOption struct {
	Label       string          `json:"label,omitempty"`
	Value       string          `json:"value"`
	Description string          `json:"description"`
	Emoji       *ComponentEmoji `json:"emoji,omitempty"`
	// Determines whenever option is selected by default or not.
	Default bool `json:"default"`
}

// SelectMenuDefaultValueType represents the type of an entity selected by default in auto-populated select menus.
type SelectMenuDefaultValueType string

// SelectMenuDefaultValue types.
const (
	SelectMenuDefaultValueUser    SelectMenuDefaultValueType = "user"
	SelectMenuDefaultValueRole    SelectMenuDefaultValueType = "role"
	SelectMenuDefaultValueChannel SelectMenuDefaultValueType = "channel"
)

// SelectMenuDefaultValue represents an entity selected by default in auto-populated select menus.
type SelectMenuDefaultValue struct {
	// ID of the entity.
	ID string `json:"id"`
	// Type of the entity.
	Type SelectMenuDefaultValueType `json:"type"`
}

// SelectMenuType represents select menu type.
type SelectMenuType ComponentType

// SelectMenu types.
const (
	StringSelectMenu      = SelectMenuType(SelectMenuComponent)
	UserSelectMenu        = SelectMenuType(UserSelectMenuComponent)
	RoleSelectMenu        = SelectMenuType(RoleSelectMenuComponent)
	MentionableSelectMenu = SelectMenuType(MentionableSelectMenuComponent)
	ChannelSelectMenu     = SelectMenuType(ChannelSelectMenuComponent)
)

// SelectMenu represents select menu component.
type SelectMenu struct {
	// Type of the select menu.
	MenuType SelectMenuType `json:"type,omitempty"`
	// CustomID is a developer-defined identifier for the select menu.
	CustomID string `json:"custom_id,omitempty"`
	// The text which will be shown in the menu if there's no default options or all options was deselected and component was closed.
	Placeholder string `json:"placeholder"`
	// This value determines the minimal amount of selected items in the menu.
	MinValues *int `json:"min_values,omitempty"`
	// This value determines the maximal amount of selected items in the menu.
	// If MaxValues or MinValues are greater than one then the user can select multiple items in the component.
	MaxValues int `json:"max_values,omitempty"`
	// List of default values for auto-populated select menus.
	// NOTE: Number of entries should be in the range defined by MinValues and MaxValues.
	DefaultValues []SelectMenuDefaultValue `json:"default_values,omitempty"`

	Options  []SelectMenuOption `json:"options,omitempty"`
	Disabled bool               `json:"disabled"`
	Required *bool              `json:"required,omitempty"`

	// NOTE: Can only be used in SelectMenu with Channel menu type.
	ChannelTypes []ChannelType `json:"channel_types,omitempty"`

	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`

	// List of values that is only populated when receiving an interaction response; do not fill this manually.
	Values []string `json:"values,omitempty"`
}

// Type is a method to get the type of a component.
func (s SelectMenu) Type() ComponentType {
	if s.MenuType != 0 {
		return ComponentType(s.MenuType)
	}
	return SelectMenuComponent
}

// MarshalJSON is a method for marshaling SelectMenu to a JSON object.
func (s SelectMenu) MarshalJSON() ([]byte, error) {
	type selectMenu SelectMenu

	return Marshal(struct {
		selectMenu
		Type ComponentType `json:"type"`
	}{
		selectMenu: selectMenu(s),
		Type:       s.Type(),
	})
}

// TextInput represents text input component.
type TextInput struct {
	CustomID    string         `json:"custom_id"`
	Label       string         `json:"label,omitempty"`
	Style       TextInputStyle `json:"style"`
	Placeholder string         `json:"placeholder,omitempty"`
	Value       string         `json:"value,omitempty"`
	Required    *bool          `json:"required,omitempty"`
	MinLength   int            `json:"min_length,omitempty"`
	MaxLength   int            `json:"max_length,omitempty"`

	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`
}

// Type is a method to get the type of a component.
func (TextInput) Type() ComponentType {
	return TextInputComponent
}

// MarshalJSON is a method for marshaling TextInput to a JSON object.
func (m TextInput) MarshalJSON() ([]byte, error) {
	type inputText TextInput

	return Marshal(struct {
		inputText
		Type ComponentType `json:"type"`
	}{
		inputText: inputText(m),
		Type:      m.Type(),
	})
}

// TextInputStyle is style of text in TextInput component.
type TextInputStyle uint

// Text styles
const (
	TextInputShort     TextInputStyle = 1
	TextInputParagraph TextInputStyle = 2
)

// Section is a top-level layout component that allows you to join text contextually with an accessory.
type Section struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`
	// Array of text display components; max of 3.
	Components []MessageComponent `json:"components"`
	// Can be Button, Thumbnail or OverflowMenu.
	Accessory MessageComponent `json:"accessory"`
}

// UnmarshalJSON is a method for unmarshaling Section from JSON
func (s *Section) UnmarshalJSON(data []byte) error {
	type section Section

	var v struct {
		section
		RawComponents []unmarshalableMessageComponent `json:"components"`
		RawAccessory  unmarshalableMessageComponent   `json:"accessory"`
	}

	err := json.Unmarshal(data, &v)
	if err != nil {
		return err
	}

	*s = Section(v.section)
	s.Accessory = v.RawAccessory.MessageComponent
	s.Components = make([]MessageComponent, len(v.RawComponents))
	for i, v := range v.RawComponents {
		s.Components[i] = v.MessageComponent
	}

	return nil
}

// Type is a method to get the type of a component.
func (Section) Type() ComponentType {
	return SectionComponent
}

// MarshalJSON is a method for marshaling Section to a JSON object.
func (s Section) MarshalJSON() ([]byte, error) {
	type section Section

	return Marshal(struct {
		section
		Type ComponentType `json:"type"`
	}{
		section: section(s),
		Type:    s.Type(),
	})
}

// TextDisplay is a top-level component that allows you to add markdown-formatted text to the message.
type TextDisplay struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID      int    `json:"id,omitempty"`
	Content string `json:"content"`
}

// Type is a method to get the type of a component.
func (TextDisplay) Type() ComponentType {
	return TextDisplayComponent
}

// MarshalJSON is a method for marshaling TextDisplay to a JSON object.
func (t TextDisplay) MarshalJSON() ([]byte, error) {
	type textDisplay TextDisplay

	return Marshal(struct {
		textDisplay
		Type ComponentType `json:"type"`
	}{
		textDisplay: textDisplay(t),
		Type:        t.Type(),
	})
}

// ThumbnailSize controls how a section thumbnail is displayed.
type ThumbnailSize uint

// Responsive sizes shrink when the message has less room.
const (
	ThumbnailSizeLargeResponsive  ThumbnailSize = 0
	ThumbnailSizeLarge            ThumbnailSize = 1
	ThumbnailSizeMediumResponsive ThumbnailSize = 2
	ThumbnailSizeMedium           ThumbnailSize = 3
	ThumbnailSizeSmall            ThumbnailSize = 4
)

// Thumbnail component can be used as an accessory for a section component.
type Thumbnail struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID          int               `json:"id,omitempty"`
	Media       UnfurledMediaItem `json:"media"`
	Description *string           `json:"description,omitempty"`
	Spoiler     bool              `json:"spoiler,omitempty"`
	Size        ThumbnailSize     `json:"size,omitempty"`
}

// Type is a method to get the type of a component.
func (Thumbnail) Type() ComponentType {
	return ThumbnailComponent
}

// MarshalJSON is a method for marshaling Thumbnail to a JSON object.
func (t Thumbnail) MarshalJSON() ([]byte, error) {
	type thumbnail Thumbnail

	return Marshal(struct {
		thumbnail
		Type ComponentType `json:"type"`
	}{
		thumbnail: thumbnail(t),
		Type:      t.Type(),
	})
}

// MediaGallery is a top-level component allows you to group images, videos or gifs into a gallery grid.
type MediaGallery struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`
	// Array of media gallery items; max of 10.
	Items []MediaGalleryItem `json:"items"`
}

// Type is a method to get the type of a component.
func (MediaGallery) Type() ComponentType {
	return MediaGalleryComponent
}

// MarshalJSON is a method for marshaling MediaGallery to a JSON object.
func (m MediaGallery) MarshalJSON() ([]byte, error) {
	type mediaGallery MediaGallery

	return Marshal(struct {
		mediaGallery
		Type ComponentType `json:"type"`
	}{
		mediaGallery: mediaGallery(m),
		Type:         m.Type(),
	})
}

// MediaGalleryItem represents an item used in MediaGallery.
type MediaGalleryItem struct {
	Media       UnfurledMediaItem `json:"media"`
	Description *string           `json:"description,omitempty"`
	Spoiler     bool              `json:"spoiler"`
}

// FileComponent is a top-level component that allows you to display an uploaded file as an attachment to the message and reference it in the component.
type FileComponent struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID      int               `json:"id,omitempty"`
	File    UnfurledMediaItem `json:"file"`
	Spoiler bool              `json:"spoiler"`
	// Name and Size are only populated in responses from Discord.
	Name string `json:"name,omitempty"`
	Size int    `json:"size,omitempty"`
}

// Type is a method to get the type of a component.
func (FileComponent) Type() ComponentType {
	return FileComponentType
}

// MarshalJSON is a method for marshaling FileComponent to a JSON object.
func (f FileComponent) MarshalJSON() ([]byte, error) {
	type fileComponent FileComponent

	return Marshal(struct {
		fileComponent
		Type ComponentType `json:"type"`
	}{
		fileComponent: fileComponent(f),
		Type:          f.Type(),
	})
}

// SeparatorSpacingSize represents spacing size around the separator.
type SeparatorSpacingSize uint

// Separator spacing sizes.
const (
	SeparatorSpacingSizeSmall SeparatorSpacingSize = 1
	SeparatorSpacingSizeLarge SeparatorSpacingSize = 2
)

// Separator is a top-level layout component that adds vertical padding and visual division between other components.
type Separator struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID int `json:"id,omitempty"`

	Divider *bool                 `json:"divider,omitempty"`
	Spacing *SeparatorSpacingSize `json:"spacing,omitempty"`
}

// Type is a method to get the type of a component.
func (Separator) Type() ComponentType {
	return SeparatorComponent
}

// MarshalJSON is a method for marshaling Separator to a JSON object.
func (s Separator) MarshalJSON() ([]byte, error) {
	type separator Separator

	return Marshal(struct {
		separator
		Type ComponentType `json:"type"`
	}{
		separator: separator(s),
		Type:      s.Type(),
	})
}

// Container is a top-level layout component.
// Containers are visually distinct from surrounding components and have an optional customizable color bar (similar to embeds).
type Container struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID          int                `json:"id,omitempty"`
	AccentColor *int               `json:"accent_color,omitempty"`
	Spoiler     bool               `json:"spoiler"`
	Components  []MessageComponent `json:"components"`
}

// Type is a method to get the type of a component.
func (Container) Type() ComponentType {
	return ContainerComponent
}

// UnmarshalJSON is a method for unmarshaling Container from JSON
func (c *Container) UnmarshalJSON(data []byte) error {
	type container Container

	var v struct {
		container
		RawComponents []unmarshalableMessageComponent `json:"components"`
	}

	err := json.Unmarshal(data, &v)
	if err != nil {
		return err
	}

	*c = Container(v.container)
	c.Components = make([]MessageComponent, len(v.RawComponents))
	for i, v := range v.RawComponents {
		c.Components[i] = v.MessageComponent
	}

	return nil
}

// MarshalJSON is a method for marshaling Container to a JSON object.
func (c Container) MarshalJSON() ([]byte, error) {
	type container Container

	return Marshal(struct {
		container
		Type ComponentType `json:"type"`
	}{
		container: container(c),
		Type:      c.Type(),
	})
}

// Label is a top-level layout component.
// Labels wrap modal components with text as a label and optional description.
type Label struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID          int              `json:"id,omitempty"`
	Label       string           `json:"label"`
	Description string           `json:"description,omitempty"`
	Component   MessageComponent `json:"component"`
}

// Type is a method to get the type of a component.
func (Label) Type() ComponentType {
	return LabelComponent
}

// UnmarshalJSON is a method for unmarshaling Label from JSON
func (l *Label) UnmarshalJSON(data []byte) error {
	type label Label

	var v struct {
		label
		RawComponent unmarshalableMessageComponent `json:"component"`
	}

	err := json.Unmarshal(data, &v)
	if err != nil {
		return err
	}

	*l = Label(v.label)
	l.Component = v.RawComponent.MessageComponent

	return nil
}

// MarshalJSON is a method for marshaling Label to a JSON object.
func (l Label) MarshalJSON() ([]byte, error) {
	type label Label

	return Marshal(struct {
		label
		Type ComponentType `json:"type"`
	}{
		label: label(l),
		Type:  l.Type(),
	})
}

// FileUpload is an interactive component that allows users to upload files in modals.
// FileUploads are available on modals. They must be placed inside a Label.
type FileUpload struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID        int      `json:"id,omitempty"`
	CustomID  string   `json:"custom_id,omitempty"`
	MinValues *int     `json:"min_values,omitempty"`
	MaxValues int      `json:"max_values,omitempty"`
	Required  *bool    `json:"required,omitempty"`
	FileTypes []string `json:"file_types,omitempty"`

	// List of values that is only populated when receiving an interaction response; do not fill this manually.
	Values []string `json:"values,omitempty"`
}

// Type is a method to get the type of a component.
func (FileUpload) Type() ComponentType {
	return FileUploadComponent
}

// MarshalJSON is a method for marshaling FileUpload to a JSON object.
func (f FileUpload) MarshalJSON() ([]byte, error) {
	type fileUpload FileUpload

	return Marshal(struct {
		fileUpload
		Type ComponentType `json:"type"`
	}{
		fileUpload: fileUpload(f),
		Type:       f.Type(),
	})
}

// RadioGroupOption represents an option for a radio group component.
type RadioGroupOption struct {
	Label       string `json:"label,omitempty"`
	Value       string `json:"value"`
	Description string `json:"description"`
	// Determines whenever option is selected by default or not.
	Default bool `json:"default"`
}

// RadioGroup is an interactive component that allows users to select one option in modals.
type RadioGroup struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID       int                `json:"id,omitempty"`
	CustomID string             `json:"custom_id,omitempty"`
	Options  []RadioGroupOption `json:"options,omitempty"`
	Required *bool              `json:"required,omitempty"`

	// Value is only populated when receiving an interaction response; do not fill this manually.
	Value *string `json:"value,omitempty"`
}

// Type is a method to get the type of a component.
func (RadioGroup) Type() ComponentType {
	return RadioGroupComponent
}

// MarshalJSON is a method for marshaling RadioGroup to a JSON object.
func (r RadioGroup) MarshalJSON() ([]byte, error) {
	type radioGroup RadioGroup

	return Marshal(struct {
		radioGroup
		Type ComponentType `json:"type"`
	}{
		radioGroup: radioGroup(r),
		Type:       r.Type(),
	})
}

// CheckboxGroupOption represents an option for a checkbox group component.
type CheckboxGroupOption struct {
	Label       string `json:"label,omitempty"`
	Value       string `json:"value"`
	Description string `json:"description"`
	// Determines whenever option is selected by default or not.
	Default bool `json:"default"`
}

// CheckboxGroup is an interactive component that allows users to select multiple options in modals.
type CheckboxGroup struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID        int                   `json:"id,omitempty"`
	CustomID  string                `json:"custom_id,omitempty"`
	MinValues *int                  `json:"min_values,omitempty"`
	MaxValues int                   `json:"max_values,omitempty"`
	Options   []CheckboxGroupOption `json:"options,omitempty"`
	Required  *bool                 `json:"required,omitempty"`

	// Values is only populated when receiving an interaction response; do not fill this manually.
	Values []string `json:"values,omitempty"`
}

// Type is a method to get the type of a component.
func (CheckboxGroup) Type() ComponentType {
	return CheckboxGroupComponent
}

// MarshalJSON is a method for marshaling CheckboxGroup to a JSON object.
func (c CheckboxGroup) MarshalJSON() ([]byte, error) {
	type checkboxGroup CheckboxGroup

	return Marshal(struct {
		checkboxGroup
		Type ComponentType `json:"type"`
	}{
		checkboxGroup: checkboxGroup(c),
		Type:          c.Type(),
	})
}

// Checkbox is an interactive component that allows users to toggle a single value in modals.
type Checkbox struct {
	// Unique identifier for the component; auto populated through increment if not provided.
	ID       int    `json:"id,omitempty"`
	CustomID string `json:"custom_id,omitempty"`
	Default  bool   `json:"default"`

	// Value is only populated when receiving an interaction response; do not fill this manually.
	Value *bool `json:"value,omitempty"`
}

// Type is a method to get the type of a component.
func (Checkbox) Type() ComponentType {
	return CheckboxComponent
}

// MarshalJSON is a method for marshaling Checkbox to a JSON object.
func (c Checkbox) MarshalJSON() ([]byte, error) {
	type checkbox Checkbox

	return Marshal(struct {
		checkbox
		Type ComponentType `json:"type"`
	}{
		checkbox: checkbox(c),
		Type:     c.Type(),
	})
}

// Collapsible groups expandable items in a Components V2 message.
// Place it at the top level or inside a Container.
type Collapsible struct {
	ID    int               `json:"id,omitempty"`
	Items []CollapsibleItem `json:"items"`
}

// CollapsibleItem holds the components shown when the user expands an item.
type CollapsibleItem struct {
	Label       string             `json:"label"`
	Description string             `json:"description,omitempty"`
	Expanded    bool               `json:"expanded,omitempty"`
	Components  []MessageComponent `json:"components"`
}

// UnmarshalJSON decodes each child using its component type.
func (item *CollapsibleItem) UnmarshalJSON(data []byte) error {
	type fields CollapsibleItem
	var v struct {
		fields
		RawComponents []unmarshalableMessageComponent `json:"components"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*item = CollapsibleItem(v.fields)
	item.Components = make([]MessageComponent, len(v.RawComponents))
	for i, child := range v.RawComponents {
		item.Components[i] = child.MessageComponent
	}
	return nil
}

// Type returns the component type.
func (Collapsible) Type() ComponentType { return CollapsibleComponent }

// MarshalJSON includes the component type in the JSON object.
func (c Collapsible) MarshalJSON() ([]byte, error) {
	type fields Collapsible
	return Marshal(struct {
		fields
		Type ComponentType `json:"type"`
	}{fields: fields(c), Type: c.Type()})
}

// OverflowMenu opens a menu of up to eight actions in a Components V2 message.
type OverflowMenu struct {
	ID     int                 `json:"id,omitempty"`
	Groups []OverflowMenuGroup `json:"groups"`
}

// OverflowMenuGroup groups menu actions under an optional heading.
type OverflowMenuGroup struct {
	Label      string           `json:"label,omitempty"`
	Components []MenuActionItem `json:"components"`
}

// MenuActionItemStyle controls how a menu action is presented.
type MenuActionItemStyle uint

// Menu action item styles.
const (
	MenuActionItemStyleDefault MenuActionItemStyle = 1
	MenuActionItemStyleDanger  MenuActionItemStyle = 2
	MenuActionItemStyleLink    MenuActionItemStyle = 3
)

// MenuActionItem sends an interaction with CustomID when clicked.
// Link items use URL instead and do not send an interaction.
type MenuActionItem struct {
	ID          int                 `json:"id,omitempty"`
	CustomID    string              `json:"custom_id,omitempty"`
	Label       string              `json:"label"`
	Style       MenuActionItemStyle `json:"style,omitempty"`
	Description string              `json:"description,omitempty"`
	URL         string              `json:"url,omitempty"`
	Emoji       *ComponentEmoji     `json:"emoji,omitempty"`
	Disabled    bool                `json:"disabled,omitempty"`
}

// Type returns the component type.
func (OverflowMenu) Type() ComponentType { return OverflowMenuComponent }

// MarshalJSON includes the component type in the JSON object.
func (c OverflowMenu) MarshalJSON() ([]byte, error) {
	type fields OverflowMenu
	return Marshal(struct {
		fields
		Type ComponentType `json:"type"`
	}{fields: fields(c), Type: c.Type()})
}

// Type returns the component type.
func (MenuActionItem) Type() ComponentType { return MenuActionItemComponent }

// MarshalJSON includes the component type in the JSON object.
func (c MenuActionItem) MarshalJSON() ([]byte, error) {
	type fields MenuActionItem
	return Marshal(struct {
		fields
		Type ComponentType `json:"type"`
	}{fields: fields(c), Type: c.Type()})
}

// ColorPicker lets a user choose an RGB color inside a modal Label.
type ColorPicker struct {
	ID       int    `json:"id,omitempty"`
	CustomID string `json:"custom_id"`
	// Required defaults to true. Default is the preselected RGB color.
	Required *bool `json:"required,omitempty"`
	Default  *int  `json:"default,omitempty"`

	// Value is the submitted RGB color, or nil if no color was chosen.
	Value *int `json:"value,omitempty"`
}

// Type returns the component type.
func (ColorPicker) Type() ComponentType { return ColorPickerComponent }

// MarshalJSON includes the component type in the JSON object.
func (c ColorPicker) MarshalJSON() ([]byte, error) {
	type fields ColorPicker
	return Marshal(struct {
		fields
		Type ComponentType `json:"type"`
	}{fields: fields(c), Type: c.Type()})
}

// UnfurledMediaItem represents an unfurled media item.
type UnfurledMediaItem struct {
	URL                 string                        `json:"url"`
	ProxyURL            string                        `json:"proxy_url,omitempty"`
	Width               int                           `json:"width,omitempty"`
	Height              int                           `json:"height,omitempty"`
	ContentType         string                        `json:"content_type,omitempty"`
	AttachmentID        string                        `json:"attachment_id,omitempty"`
	LoadingState        UnfurledMediaItemLoadingState `json:"loading_state,omitempty"`
	Flags               MessageAttachmentFlags        `json:"flags,omitempty"`
	Placeholder         string                        `json:"placeholder,omitempty"`
	ContentScanMetadata *ContentScanMetadata          `json:"content_scan_metadata,omitempty"`
}

// ContentScanMetadata contains Discord's content scanning results for media.
// It may be absent initially and arrive in a later MessageUpdate event.
// This is response metadata populated by Discord, not settable by applications.
// https://docs.discord.com/developers/components/reference#content-scan-metadata-structure
type ContentScanMetadata struct {
	Flags ContentScanMetadataFlags `json:"flags"`
}

// ContentScanMetadataFlags is the flags of content scan metadata.
// These use different bits from MessageAttachmentFlags and MessageEmbedFlags.
type ContentScanMetadataFlags int

// Valid ContentScanMetadataFlags values.
const (
	ContentScanMetadataFlagsIsExplicitContent ContentScanMetadataFlags = 1 << 0
	ContentScanMetadataFlagsIsGoreContent     ContentScanMetadataFlags = 1 << 1
	ContentScanMetadataFlagsIsSelfHarmContent ContentScanMetadataFlags = 1 << 2
)

// UnfurledMediaItemLoadingState is the loading state of the unfurled media item.
type UnfurledMediaItemLoadingState uint

// Unfurled media item loading states.
const (
	UnfurledMediaItemLoadingStateUnknown        UnfurledMediaItemLoadingState = 0
	UnfurledMediaItemLoadingStateLoading        UnfurledMediaItemLoadingState = 1
	UnfurledMediaItemLoadingStateLoadingSuccess UnfurledMediaItemLoadingState = 2
	UnfurledMediaItemLoadingStateLoadedNotFound UnfurledMediaItemLoadingState = 3
)

// ResolvedUnfurledMediaItem represents a resolved unfurled media item.
type ResolvedUnfurledMediaItem struct {
	URL                 string                        `json:"url"`
	ProxyURL            string                        `json:"proxy_url"`
	Width               int                           `json:"width"`
	Height              int                           `json:"height"`
	ContentType         string                        `json:"content_type"`
	AttachmentID        string                        `json:"attachment_id,omitempty"`
	LoadingState        UnfurledMediaItemLoadingState `json:"loading_state,omitempty"`
	Flags               MessageAttachmentFlags        `json:"flags,omitempty"`
	Placeholder         string                        `json:"placeholder,omitempty"`
	ContentScanMetadata *ContentScanMetadata          `json:"content_scan_metadata,omitempty"`
}
