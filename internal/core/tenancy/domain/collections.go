package domain

// PermissionManageCollections creates, renames, describes and removes the
// collections of one organization. It opens no content: managing a collection
// never reads its passages. The collections context owns collections; this
// catalogue only says which roles may manage them.
const PermissionManageCollections Permission = "manage_collections"
