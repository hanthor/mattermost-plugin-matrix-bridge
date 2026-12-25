package main

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mattermost/logr/v2"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/command"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/matrix"
	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/store/kvstore"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
	"github.com/pkg/errors"
)

const (
	// DefaultMaxProfileImageSize is the default maximum size for profile images (6MB)
	DefaultMaxProfileImageSize = 6 * 1024 * 1024
	// DefaultMaxFileSize is the default maximum size for file attachments (50MB)
	DefaultMaxFileSize = 50 * 1024 * 1024
)

// Plugin implements the interface expected by the Mattermost server to communicate between the server and plugin processes.
type Plugin struct {
	plugin.MattermostPlugin

	// kvstore is the client used to read/write KV records for this plugin.
	kvstore kvstore.KVStore

	// encryption is the bridge bot's end-to-end encryption device.
	encryption encryptionState

	// client is the Mattermost server API client.
	client *pluginapi.Client

	// commandClient is the client used to register and execute slash commands.
	commandClient command.Command

	// matrixClient is the client used to communicate with Matrix servers.
	matrixClient *matrix.Client

	// postTracker tracks post creation timestamps to detect redundant edits
	postTracker *PostTracker

	// pendingFiles tracks uploaded files awaiting their posts
	pendingFiles *PendingFileTracker

	// metrics collects telemetry and performance data
	metrics *Metrics

	// Caches for frequently accessed data
	ghostUserCache      *Cache
	roomMappingCache    *Cache
	roomMembershipCache *Cache

	// dmMu guards the lists of direct message invitations waiting for an answer.
	dmMu     sync.Mutex
	dmOpenMu sync.Mutex // one direct conversation is opened at a time

	// pollMu serialises changes to a poll's votes on this node.
	pollMu sync.Mutex

	// readMu handles read receipts from Matrix one at a time; markRead replaces
	// the REST call in tests.
	readMu   sync.Mutex
	markRead channelReader

	// bridgeInfoMu serialises bridge-information updates.
	bridgeInfoMu sync.Mutex

	// Event queue for asynchronous task processing
	eventQueue *EventQueue

	// inbox journals Matrix events until their handlers finish.
	inbox inboxState
	// realtime is the typing/presence/receipt event client (see realtime.go).
	realtime realtimeState

	// recentTransactions is the in-memory part of transaction deduplication
	// (transaction ID -> time handled); historyRuns marks channels whose history
	// import is running on this node.
	recentTransactions sync.Map
	historyRuns        sync.Map

	// outbox journals Mattermost changes until the homeserver has them.
	outbox outboxState

	// Batcher for grouping reactions
	reactionBatcher *Batcher

	// remoteID is the identifier returned by RegisterPluginForSharedChannels
	remoteID string

	backgroundJob *cluster.Job

	// configurationLock synchronizes access to the configuration.
	configurationLock sync.RWMutex

	// configuration is the active plugin configuration. Consult getConfiguration and
	// setConfiguration for usage.
	configuration *configuration

	// Logr instance specifically for logging Matrix transactions.
	transactionLogger logr.Logger

	// logger is the main logger for the plugin
	logger Logger

	// maxProfileImageSize is the maximum size for profile images in bytes
	maxProfileImageSize int64

	// maxFileSize is the maximum size for file attachments in bytes
	maxFileSize int64

	// Bridge components for dependency injection architecture
	mattermostToMatrixBridge *MattermostToMatrixBridge
	matrixToMattermostBridge *MatrixToMattermostBridge
}

// OnActivate is invoked when the plugin is activated. If an error is returned, the plugin will be deactivated.
func (p *Plugin) OnActivate() error {
	var err error
	p.transactionLogger, err = CreateTransactionLogger()
	if err != nil {
		return errors.Wrap(err, "failed to create transaction logger")
	}

	p.client = pluginapi.NewClient(p.API, p.Driver)

	// Initialize the logger
	p.logger = NewPluginAPILogger(p.API)

	p.kvstore = kvstore.NewKVStore(p.client)

	// Re-apply the pinned account mode now that the store is available; the
	// first configuration change arrives before activation.
	pinned := p.getConfiguration().Clone()
	p.applyAccountModeLock(pinned)
	p.setConfiguration(pinned)

	p.postTracker = NewPostTracker(DefaultPostTrackerMaxEntries)
	p.pendingFiles = NewPendingFileTracker()
	p.metrics = NewMetrics()

	// Initialize caches with reasonable defaults
	// Ghost users: 1000 entries, 1 hour TTL (rarely change once created)
	p.ghostUserCache = NewCache(1000, 1*time.Hour)
	// Room mappings: 500 entries, 1 hour TTL (channels/rooms don't change often)
	p.roomMappingCache = NewCache(500, 1*time.Hour)
	// Room membership: 2000 entries, 15 minute TTL (users can leave/join)
	p.roomMembershipCache = NewCache(2000, 15*time.Minute)

	// Initialize file size limits with default values
	p.maxProfileImageSize = DefaultMaxProfileImageSize
	p.maxFileSize = DefaultMaxFileSize

	// Initialize event queue: 4 workers, 1000 buffer
	p.eventQueue = NewEventQueue(4, 1000, p.logger, p.metrics)
	p.eventQueue.MaxAttempts = inboxAttempts
	p.eventQueue.RetryBackoff = []time.Duration{500 * time.Millisecond, 2 * time.Second}
	p.eventQueue.OnFinalFailure = p.onTaskFailed
	p.eventQueue.Start()

	// Initialize reaction batcher with 100ms timeout
	p.reactionBatcher = NewBatcher(100*time.Millisecond, p.processReactionBatch)

	p.initMatrixClient()

	// Make sure the bridge bot exists on the homeserver before it joins rooms.
	if cfg := p.getConfiguration(); cfg.EnableSync && cfg.MatrixServerURL != "" && cfg.MatrixASToken != "" {
		if err := p.matrixClient.EnsureBotRegistered(); err != nil {
			p.logger.LogWarn("Could not register the bridge bot on the homeserver", "error", err)
		}
	}

	// Run KV store migrations before initializing bridges
	if err := p.runKVStoreMigrations(); err != nil {
		return errors.Wrap(err, "failed to run KV store migrations")
	}

	// Register for shared channels first to get remote ID
	if err := p.registerForSharedChannels(); err != nil {
		p.logger.LogWarn("Failed to register for shared channels", "error", err)
	}

	// Initialize bridge components after getting remote ID
	p.initBridges()
	p.startEncryption()
	p.startRealtime()
	p.startInbox()
	p.startOutbox()

	p.commandClient = command.NewCommandHandler(p)

	job, err := cluster.Schedule(
		p.API,
		"BackgroundJob",
		cluster.MakeWaitForRoundedInterval(profileSweepInterval),
		p.runJob,
	)
	if err != nil {
		return errors.Wrap(err, "failed to schedule background job")
	}

	p.backgroundJob = job

	return nil
}

// OnDeactivate is invoked when the plugin is deactivated.
func (p *Plugin) OnDeactivate() error {
	p.stopEncryption()
	p.stopRealtime()
	p.stopInbox()
	p.stopOutbox()
	if p.reactionBatcher != nil {
		p.reactionBatcher.FlushAll()
	}
	if p.eventQueue != nil {
		p.eventQueue.Stop()
	}
	if p.backgroundJob != nil {
		if err := p.backgroundJob.Close(); err != nil {
			p.logger.LogError("Failed to close background job", "err", err)
		}
	}
	return nil
}

// ExecuteCommand executes the commands that were registered in the NewCommandHandler function.
func (p *Plugin) ExecuteCommand(_ *plugin.Context, args *model.CommandArgs) (*model.CommandResponse, *model.AppError) {
	response, err := p.commandClient.Handle(args)
	if err != nil {
		return nil, model.NewAppError("ExecuteCommand", "plugin.command.execute_command.app_error", nil, err.Error(), http.StatusInternalServerError)
	}
	return response, nil
}

func (p *Plugin) initMatrixClient() {
	config := p.getConfiguration()
	rateLimitMode := matrix.ParseRateLimitingMode(config.RateLimitingMode)
	rateLimitConfig := matrix.GetRateLimitConfigByMode(rateLimitMode)
	p.matrixClient = matrix.NewClientWithRateLimit(config.MatrixServerURL, config.MatrixASToken, p.remoteID, p.API, rateLimitConfig)
	p.matrixClient.SetSharedSentStore(sharedSentStore{p})
	if mgr := p.cryptoManager(); mgr != nil {
		p.matrixClient.SetRoomCrypto(mgr)
	}
	// Decided when a room is created: encryption has to be running by then, or
	// the bridge could not send into the room it just made.
	p.matrixClient.SetEncryptDirectRooms(p.directRoomsEncrypted)
	if config.MatrixServerDomain != "" {
		// The homeserver's server_name may differ from the hostname in the URL.
		p.matrixClient.SetServerDomain(config.MatrixServerDomain)
	}
}

func (p *Plugin) initBridges() {
	// Create shared utilities
	sharedUtils := NewBridgeUtils(BridgeUtilsConfig{
		Logger:              p.logger,
		API:                 p.API,
		KVStore:             p.kvstore,
		MatrixClient:        p.matrixClient,
		RemoteID:            p.remoteID,
		MaxProfileImageSize: p.maxProfileImageSize,
		MaxFileSize:         p.maxFileSize,
		ConfigGetter:        p,
		Metrics:             p.metrics,
		GhostUserCache:      p.ghostUserCache,
		RoomMappingCache:    p.roomMappingCache,
		RoomMembershipCache: p.roomMembershipCache,
		EmojiCreator:        p.createEmojiAsBot,
	})

	// Create bridge instances
	p.mattermostToMatrixBridge = NewMattermostToMatrixBridge(sharedUtils, p.pendingFiles, p.postTracker)
	p.matrixToMattermostBridge = NewMatrixToMattermostBridge(sharedUtils)
}

func (p *Plugin) registerForSharedChannels() error {
	// Get the bot user ID or use a system admin
	botUser, err := p.API.GetUserByUsername("mattermost-bridge")
	var creatorID string
	if err != nil {
		// Fallback to getting any system admin
		users, err2 := p.API.GetUsers(&model.UserGetOptions{
			Page:    0,
			PerPage: 1,
		})
		if err2 != nil || len(users) == 0 {
			return errors.New("failed to find a valid creator user")
		}
		creatorID = users[0].Id
	} else {
		creatorID = botUser.Id
	}

	opts := model.RegisterPluginOpts{
		Displayname:  "Matrix_Bridge",
		PluginID:     "com.mattermost.plugin-matrix-bridge",
		CreatorID:    creatorID,
		AutoShareDMs: false,
		AutoInvited:  false,
	}

	remoteID, appErr := p.API.RegisterPluginForSharedChannels(opts)
	if appErr != nil {
		return errors.Wrap(appErr, "failed to register plugin for shared channels")
	}

	// Store the remote ID for use in sync operations
	p.remoteID = remoteID

	p.logger.LogInfo("Successfully registered plugin for shared channels", "remote_id", remoteID)
	return nil
}

// PluginAccessor interface implementation for command handlers

// GetMatrixClient returns the Matrix client instance
func (p *Plugin) GetMatrixClient() *matrix.Client {
	return p.matrixClient
}

// GetKVStore returns the KV store instance
func (p *Plugin) GetKVStore() kvstore.KVStore {
	return p.kvstore
}

// InvalidateChannelMapping drops the cached channel → room lookup after a
// mapping was created, changed or removed outside the bridge utilities.
func (p *Plugin) InvalidateChannelMapping(channelID string) {
	if p.roomMappingCache != nil {
		p.roomMappingCache.Delete(kvstore.BuildChannelMappingKey(channelID))
	}
	// A mapping changed: tell the other nodes, and refresh the room's
	// bridge-information event.
	go p.publishChannelInvalidation(channelID)
	go p.syncBridgeInfoSafely(channelID)
	go p.baselineChannelState(channelID)
}

// GetConfiguration returns the plugin configuration
func (p *Plugin) GetConfiguration() command.Configuration {
	return p.getConfiguration()
}

// GetMetrics returns the metrics collector wrapped to satisfy the command interface
func (p *Plugin) GetMetrics() command.MetricsProvider {
	return p.metrics
}

// CreateOrGetGhostUser gets an existing ghost user or creates a new one for a Mattermost user
func (p *Plugin) CreateOrGetGhostUser(mattermostUserID string) (string, error) {
	return p.mattermostToMatrixBridge.ensureAccount(mattermostUserID)
}

// GetMatrixUserIDFromMattermostUser looks up the original Matrix user ID for a remote Mattermost user
func (p *Plugin) GetMatrixUserIDFromMattermostUser(mattermostUserID string) (string, error) {
	return p.mattermostToMatrixBridge.GetMatrixUserIDFromMattermostUser(mattermostUserID)
}

// GetPluginAPI returns the Mattermost plugin API
func (p *Plugin) GetPluginAPI() plugin.API {
	return p.API
}

// GetPluginAPIClient returns the pluginapi client
func (p *Plugin) GetPluginAPIClient() *pluginapi.Client {
	return p.client
}

// GetRemoteID returns the plugin's remote ID for shared channel operations
func (p *Plugin) GetRemoteID() string {
	return p.remoteID
}

// RunKVStoreMigrations exposes migration functionality to command handlers
func (p *Plugin) RunKVStoreMigrations() error {
	return p.runKVStoreMigrations()
}

// RunKVStoreMigrationsWithResults exposes migration functionality to command handlers and returns detailed results
func (p *Plugin) RunKVStoreMigrationsWithResults() (*command.MigrationResult, error) {
	result, err := p.runKVStoreMigrationsWithResults()
	if err != nil {
		return nil, err
	}

	// Convert from internal MigrationResult to command.MigrationResult
	return &command.MigrationResult{
		UserMappingsCreated:      result.UserMappingsCreated,
		ChannelMappingsCreated:   result.ChannelMappingsCreated,
		RoomMappingsCreated:      result.RoomMappingsCreated,
		DMMappingsCreated:        result.DMMappingsCreated,
		ReverseDMMappingsCreated: result.ReverseDMMappingsCreated,
	}, nil
}

// UserHasJoinedChannel is called when a user joins or is added to a channel
func (p *Plugin) UserHasJoinedChannel(_ *plugin.Context, channelMember *model.ChannelMember, actor *model.User) {
	config := p.getConfiguration()
	if !config.EnableSync {
		return
	}

	if p.matrixClient == nil {
		p.logger.LogError("Matrix client not initialized")
		return
	}

	// First check if this channel is bridged to Matrix
	matrixRoomID, err := p.mattermostToMatrixBridge.GetMatrixRoomID(channelMember.ChannelId)
	if err != nil || matrixRoomID == "" {
		// Channel is not bridged to Matrix, nothing to do
		p.logger.LogDebug("Channel not bridged to Matrix, skipping user join sync", "channel_id", channelMember.ChannelId)
		return
	}

	// Get the user who joined the channel
	// If the actor is the same as the user who joined, use the provided actor to avoid API call
	var user *model.User
	if actor != nil && actor.Id == channelMember.UserId {
		user = actor
	} else {
		var appErr *model.AppError
		user, appErr = p.API.GetUser(channelMember.UserId)
		if appErr != nil {
			// Log the failure with context about both fallback methods
			if actor == nil {
				p.logger.LogError("Failed to get user who joined channel - no actor provided and GetUser API call failed",
					"error", appErr,
					"user_id", channelMember.UserId,
					"channel_id", channelMember.ChannelId,
					"troubleshooting", "both actor parameter and GetUser API call failed")
			} else {
				p.logger.LogError("Failed to get user who joined channel - actor provided but user ID mismatch, GetUser API call also failed",
					"error", appErr,
					"user_id", channelMember.UserId,
					"actor_id", actor.Id,
					"channel_id", channelMember.ChannelId,
					"troubleshooting", "actor user ID did not match channel member user ID, and GetUser API call failed")
			}
			return
		}
	}

	p.logger.LogDebug("User joined bridged channel",
		"user_id", user.Id,
		"username", user.Username,
		"channel_id", channelMember.ChannelId,
		"matrix_room_id", matrixRoomID,
		"is_remote", user.IsRemote())

	// If this is a Matrix-originated user (remote), invite them to the corresponding Matrix room
	if user.IsRemote() {
		if err := p.inviteRemoteUserToMatrixRoom(user, channelMember.ChannelId); err != nil {
			p.logger.LogError("Failed to invite remote user to Matrix room", "error", err, "user_id", user.Id, "username", user.Username, "channel_id", channelMember.ChannelId)
		}
	} else {
		// This is a local Mattermost user. Ghosts are created when the account
		// is, so bring the name and avatar up to date before people see it.
		p.mattermostToMatrixBridge.syncProfileIfChanged(user)
		matrixUserID, err := p.mattermostToMatrixBridge.ensureAccount(user.Id)
		if err != nil {
			p.logger.LogError("Failed to create or get the Matrix account for the user", "error", err, "user_id", user.Id, "username", user.Username)
			return
		}

		// Resolve room alias to room ID if needed
		resolvedRoomID, err := p.matrixClient.ResolveRoomAlias(matrixRoomID)
		if err != nil {
			p.logger.LogError("Failed to resolve Matrix room identifier", "error", err, "room_identifier", matrixRoomID)
			return
		}

		// A person who sends as their own Matrix account joins with it.
		if link, linked := p.identity().Link(user.Id); linked && link.Puppeted() && link.MatrixUserID == matrixUserID {
			if err := p.mattermostToMatrixBridge.ensureSenderInRoom(p.matrixClient.AsPuppet(link.AccessToken), matrixUserID, resolvedRoomID, user.Id); err != nil {
				p.logger.LogWarn("The person's own Matrix account could not join the room", "error", err, "matrix_user_id", matrixUserID, "room_id", resolvedRoomID)
			}
			return
		}

		// Try to join the user to the Matrix room (handles both public and private rooms)
		if err := p.matrixClient.InviteAndJoinGhostUser(resolvedRoomID, matrixUserID); err != nil {
			p.logger.LogError("Failed to join user to Matrix room", "error", err, "matrix_user_id", matrixUserID, "room_id", resolvedRoomID, "mattermost_user_id", user.Id)
		} else {
			p.logger.LogInfo("Successfully joined user to Matrix room", "matrix_user_id", matrixUserID, "room_id", resolvedRoomID, "mattermost_user_id", user.Id, "username", user.Username, "mirror_mode", config.EnableMirrorMode)
		}
	}
}

// UserHasBeenCreated is called when a new user is created in Mattermost
func (p *Plugin) UserHasBeenCreated(_ *plugin.Context, user *model.User) {
	if user.IsBot {
		return
	}

	config := p.getConfiguration()
	if !config.EnableSync {
		return
	}

	p.logger.LogDebug("User created, ensuring Matrix ghost user exists", "user_id", user.Id, "username", user.Username)
	if _, err := p.CreateOrGetGhostUser(user.Id); err != nil {
		p.logger.LogError("Failed to create ghost user for new user", "user_id", user.Id, "username", user.Username, "error", err)
	}
}

// ChannelHasBeenCreated is called when a new channel is created in Mattermost
func (p *Plugin) ChannelHasBeenCreated(_ *plugin.Context, channel *model.Channel) {
	config := p.getConfiguration()
	if !config.EnableSync || p.matrixClient == nil || config.CutoverMode {
		return
	}

	// We support bridging Public (Open) and Private channels
	isPublic := channel.Type == model.ChannelTypeOpen
	if !isPublic && channel.Type != model.ChannelTypePrivate {
		// Ignore DMs, GM, etc. for now, only handle standard channels
		return
	}
	if isMatrixDMChannel(channel) {
		return // the conversation already has its room
	}

	p.logger.LogInfo("New channel created, creating Matrix room", "channel_id", channel.Id, "channel_name", channel.Name, "type", channel.Type)

	// Use the configured Matrix server domain (the server_name, not the URL domain)
	serverDomain := config.MatrixServerDomain
	if serverDomain == "" {
		// Fallback: extract from MatrixServerURL if not configured
		if u, err := url.Parse(config.MatrixServerURL); err == nil {
			host := u.Host
			if strings.Contains(host, ":") {
				host = strings.Split(host, ":")[0]
			}
			serverDomain = host
		} else {
			serverDomain = "example.com"
		}
	}

	// Prepare room details
	roomName := channel.DisplayName
	if roomName == "" {
		roomName = channel.Name
	}
	topic := channel.Header
	if topic == "" {
		topic = channel.Purpose
	}

	// Get team name to include in room alias (prevents collisions across teams)
	teamName := ""
	if channel.TeamId != "" && p.API != nil {
		if team, err := p.API.GetTeam(channel.TeamId); err == nil && team != nil {
			teamName = team.Name
		}
	}

	// Create the Matrix room
	// Note: isPublic flag controls visibility and presets (PublicChat vs PrivateChat)
	// In Mirror Mode, skip the _mattermost_ prefix for clean room names
	p.logger.LogInfo("Creating Matrix room", "channel_name", channel.Name, "team_name", teamName, "mirror_mode_enabled", config.EnableMirrorMode, "skip_prefix", config.EnableMirrorMode)
	roomID, err := p.matrixClient.CreateRoom(roomName, topic, serverDomain, isPublic, channel.Id, config.EnableMirrorMode, teamName)
	if err != nil {
		p.logger.LogError("Failed to create Matrix room for new channel", "channel_name", channel.Name, "error", err)
		return
	}

	p.logger.LogInfo("Created Matrix room for new channel", "room_id", roomID, "channel_name", channel.Name)

	// An administrator may have mapped the channel while the room was being
	// created (/matrix create or /matrix map); never overwrite that.
	mappingKey := kvstore.BuildChannelMappingKey(channel.Id)
	if existing, err := p.kvstore.Get(mappingKey); err == nil && len(existing) > 0 && string(existing) != roomID {
		p.logger.LogInfo("Channel was mapped while its room was being created; keeping the existing mapping", "channel_id", channel.Id, "existing_room", string(existing), "unused_room", roomID)
		if err := p.matrixClient.LeaveRoomAsUser(roomID, p.BridgeBotUserID()); err != nil {
			p.logger.LogDebug("Could not leave unused auto-created room", "room_id", roomID, "error", err)
		}
		return
	}

	// Automatically map the created room to this channel (both directions)
	if err := p.kvstore.Set(mappingKey, []byte(roomID)); err != nil {
		p.logger.LogError("Failed to save channel mapping", "error", err, "channel_id", channel.Id, "room_id", roomID)
	}

	// Store reverse mapping: room_mapping_<roomID> -> channelID
	roomMappingKey := kvstore.BuildRoomMappingKey(roomID)
	if err := p.kvstore.Set(roomMappingKey, []byte(channel.Id)); err != nil {
		p.logger.LogError("Failed to save reverse room mapping", "error", err, "channel_id", channel.Id, "room_id", roomID)
	}
	p.InvalidateChannelMapping(channel.Id)

	// If the channel belongs to a team, add it to the team's Matrix space
	if channel.TeamId != "" {
		// Look up Space ID for the team
		spaceIDBytes, err := p.kvstore.Get(kvstore.BuildTeamMappingKey(channel.TeamId))
		if err == nil && spaceIDBytes != nil {
			spaceID := string(spaceIDBytes)
			if err := p.matrixClient.AddSpaceChild(spaceID, roomID, []string{serverDomain}); err != nil {
				p.logger.LogError("Failed to add room to team space", "error", err, "space_id", spaceID, "room_id", roomID)
			} else {
				p.logger.LogDebug("Added room to team space", "space_id", spaceID, "room_id", roomID)
			}
		}
	}
}

// MessageHasBeenPosted is called when a new message is posted in Mattermost
func (p *Plugin) MessageHasBeenPosted(_ *plugin.Context, post *model.Post) {
	config := p.getConfiguration()
	if !config.EnableSync || p.mattermostToMatrixBridge == nil {
		return
	}

	// Skip posts that came from Matrix to avoid loops. The prop is written as a
	// bool by the inbound bridge, but accept the string form as well.
	if post.UserId == "" || postOriginatedFromMatrix(post) {
		return
	}

	// Join and leave notices are already mirrored as room membership; relaying
	// the system post too would show them twice in Matrix.
	if post.IsJoinLeaveMessage() {
		return
	}

	if post.Type == bridgeNoticePostType {
		return
	}

	// A rename, header or purpose change and archiving each leave a system
	// post: that is the cue to bring the room's name, topic and archived notice
	// up to date. Such posts are not relayed as messages.
	if isChannelStatePost(post.Type) {
		go p.syncChannelStateFromPost(post.ChannelId, post.Type)
		return
	}

	// Check if this channel is mapped to a Matrix room
	mappingKey := kvstore.BuildChannelMappingKey(post.ChannelId)
	roomIDBytes, err := p.kvstore.Get(mappingKey)
	if err != nil || len(roomIDBytes) == 0 {
		// No mapping: only a direct conversation everyone agreed to bridge
		// gets a room made for it.
		if !p.shouldBridgeUnmappedPost(post.ChannelId) {
			return
		}
		if err := p.mattermostToMatrixBridge.SyncPostToMatrix(post, post.ChannelId); err != nil {
			p.logger.LogError("Failed to sync direct message to Matrix", "error", err, "post_id", post.Id)
		}
		return
	}

	// Shared channels are delivered through OnSharedChannelsSyncMsg, which also
	// carries attachments. Let that path own them so a post is never sent twice.
	if channel, appErr := p.API.GetChannel(post.ChannelId); appErr == nil && channel != nil && channel.IsShared() {
		return
	}

	roomID := string(roomIDBytes)
	p.logger.LogDebug("Syncing message to Matrix", "channel_id", post.ChannelId, "room_id", roomID, "post_id", post.Id)

	// The post is journaled and sent in order with the channel's other changes;
	// attachments are uploaded as part of sending it.
	p.sendOutbound(outboxOpPost, post, nil, post.ChannelId)
}

// postOriginatedFromMatrix reports whether a post was created by the inbound
// bridge.
func postOriginatedFromMatrix(post *model.Post) bool {
	switch v := post.GetProp("from_matrix").(type) {
	case bool:
		return v
	case string:
		return v == "true"
	default:
		return false
	}
}

// stageAttachmentsForPost uploads the post's files to the Matrix media
// repository and registers them as pending so SyncPostToMatrix sends them with
// the message. Shared channels receive files through
// OnSharedChannelsAttachmentSyncMsg instead.
func (p *Plugin) stageAttachmentsForPost(post *model.Post) {
	if len(post.FileIds) == 0 || p.matrixClient == nil || p.pendingFiles == nil {
		return
	}
	for _, fileID := range post.FileIds {
		fi, appErr := p.API.GetFileInfo(fileID)
		if appErr != nil {
			p.logger.LogWarn("Failed to get file info for attachment", "error", appErr, "file_id", fileID, "post_id", post.Id)
			continue
		}
		if fi.Size > p.maxFileSize {
			p.logger.LogWarn("Skipping attachment larger than the configured limit", "file_id", fileID, "size", fi.Size, "limit", p.maxFileSize)
			p.noticeFileNotSent(post.ChannelId, fi.Name, fi.Size)
			continue
		}
		data, appErr := p.API.GetFile(fileID)
		if appErr != nil {
			p.logger.LogWarn("Failed to read attachment", "error", appErr, "file_id", fileID, "post_id", post.Id)
			continue
		}
		roomIdentifier, _ := p.mattermostToMatrixBridge.GetMatrixRoomID(post.ChannelId)
		mxcURI, encFile, err := p.uploadAttachment(roomIdentifier, data, fi.Name, fi.MimeType)
		if err != nil {
			p.logger.LogWarn("Failed to upload attachment to Matrix", "error", err, "file_id", fileID, "post_id", post.Id)
			continue
		}
		p.pendingFiles.AddFile(post.Id, &PendingFile{
			FileID:   fi.Id,
			Filename: fi.Name,
			MxcURI:   mxcURI,
			MimeType: fi.MimeType,
			Size:     fi.Size,
			Width:    fi.Width,
			Height:   fi.Height,
			File:     encFile,
		})
	}
}

// UserHasLeftChannel is called when a user leaves or is removed from a channel.
// The user's ghost leaves the mapped Matrix room so membership stays in sync.
func (p *Plugin) UserHasLeftChannel(_ *plugin.Context, channelMember *model.ChannelMember, actor *model.User) {
	config := p.getConfiguration()
	if !config.EnableSync || p.matrixClient == nil || p.mattermostToMatrixBridge == nil {
		return
	}

	// Someone else removing a person is a kick in the room.
	if actor != nil && actor.Id != channelMember.UserId {
		p.kickIfRemoved(channelMember, actor)
	}

	roomIdentifier, err := p.mattermostToMatrixBridge.GetMatrixRoomID(channelMember.ChannelId)
	if err != nil || roomIdentifier == "" {
		return
	}

	user, appErr := p.API.GetUser(channelMember.UserId)
	if appErr != nil {
		p.logger.LogWarn("Failed to get user for leave sync", "error", appErr, "user_id", channelMember.UserId)
		return
	}
	if user.IsRemote() {
		// Matrix-originated users leave on the Matrix side themselves.
		return
	}

	ghostUserID, exists := p.mattermostToMatrixBridge.getGhostUser(user.Id)
	if !exists {
		return
	}

	roomID, err := p.matrixClient.ResolveRoomAlias(roomIdentifier)
	if err != nil {
		p.logger.LogWarn("Failed to resolve room for leave sync", "error", err, "room", roomIdentifier)
		return
	}

	if err := p.matrixClient.LeaveRoomAsUser(roomID, ghostUserID); err != nil {
		p.logger.LogWarn("Failed to remove ghost user from Matrix room", "error", err, "ghost_user_id", ghostUserID, "room_id", roomID)
		return
	}

	// Forget the cached membership so a later re-join is synced again.
	membershipKey := kvstore.BuildGhostRoomKey(user.Id, roomID)
	if p.roomMembershipCache != nil {
		p.roomMembershipCache.Delete(membershipKey)
	}
	if err := p.kvstore.Delete(membershipKey); err != nil {
		p.logger.LogDebug("Failed to clear ghost room membership", "error", err, "key", membershipKey)
	}

	p.logger.LogInfo("Ghost user left Matrix room after leaving channel", "ghost_user_id", ghostUserID, "room_id", roomID, "channel_id", channelMember.ChannelId)
}

// MessageHasBeenDeleted redacts the Matrix event of a post deleted in
// Mattermost. Shared channels deliver deletions through
// OnSharedChannelsSyncMsg instead, so they are skipped here.
func (p *Plugin) MessageHasBeenDeleted(_ *plugin.Context, post *model.Post) {
	config := p.getConfiguration()
	if !config.EnableSync || p.mattermostToMatrixBridge == nil || post == nil || postOriginatedFromMatrix(post) {
		return
	}

	roomIDBytes, err := p.kvstore.Get(kvstore.BuildChannelMappingKey(post.ChannelId))
	if err != nil || roomIDBytes == nil {
		return
	}

	if channel, appErr := p.API.GetChannel(post.ChannelId); appErr == nil && channel != nil && channel.IsShared() {
		return
	}

	p.sendOutbound(outboxOpDelete, post, nil, post.ChannelId)
}

// TeamHasBeenCreated is called when a new team is created in Mattermost
func (p *Plugin) TeamHasBeenCreated(_ *plugin.Context, team *model.Team) {
	config := p.getConfiguration()
	if !config.EnableSync || p.matrixClient == nil {
		return
	}

	p.logger.LogInfo("New team created, creating Matrix space", "team_id", team.Id, "team_name", team.Name)

	// Create Matrix Space
	// Note: CreateSpace automatically handles server domain for alias creation
	spaceID, err := p.matrixClient.CreateSpace(team.DisplayName, team.Description, team.Name)
	if err != nil {
		p.logger.LogError("Failed to create Matrix space for team", "team_name", team.Name, "error", err)
		return
	}

	p.logger.LogInfo("Created Matrix space for new team", "space_id", spaceID, "team_name", team.Name)

	// Save mapping
	if err := p.kvstore.Set(kvstore.BuildTeamMappingKey(team.Id), []byte(spaceID)); err != nil {
		p.logger.LogError("Failed to save team mapping", "error", err, "team_id", team.Id, "space_id", spaceID)
	}
}

// SyncUser syncs a Mattermost user to Matrix
func (p *Plugin) SyncUser(userID string) error {
	user, err := p.API.GetUser(userID)
	if err != nil {
		return errors.Wrap(err, "failed to get user")
	}

	if _, err := p.CreateOrGetGhostUser(userID); err != nil {
		return errors.Wrap(err, "failed to ensure ghost user")
	}

	if err := p.mattermostToMatrixBridge.SyncUserToMatrix(user); err != nil {
		return errors.Wrap(err, "failed to sync user profile")
	}

	return nil
}

// SyncTeam syncs a Mattermost team to Matrix (Space)
func (p *Plugin) SyncTeam(teamID string) error {
	team, err := p.API.GetTeam(teamID)
	if err != nil {
		return errors.Wrap(err, "failed to get team")
	}

	p.TeamHasBeenCreated(nil, team)
	return nil
}

// SyncChannel syncs a Mattermost channel to Matrix (Room)
func (p *Plugin) SyncChannel(channelID string) error {
	channel, err := p.API.GetChannel(channelID)
	if err != nil {
		return errors.Wrap(err, "failed to get channel")
	}

	p.ChannelHasBeenCreated(nil, channel)
	return nil
}

// See https://developers.mattermost.com/extend/plugins/server/reference/
