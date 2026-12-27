package minecraft

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/buf"
	"github.com/layou233/zbproxy/v3/common/bufio"
	"github.com/layou233/zbproxy/v3/common/mcprotocol"
	"github.com/layou233/zbproxy/v3/common/network"
	"github.com/layou233/zbproxy/v3/common/network/socks"
	"github.com/layou233/zbproxy/v3/common/proxyprotocol"
	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/layou233/zbproxy/v3/config"
	"github.com/layou233/zbproxy/v3/version"

	"github.com/phuslu/log"
	"github.com/zhangyunhao116/fastrand"
)

var minecraftSRV = &adapter.SRVMetadata{ServiceName: "minecraft"}

// httpClient is shared across all outbound API calls so keep-alive connections
// are reused between logins, and its Timeout bounds every request so a hung
// third-party API can't block player logins or leak goroutines forever.
var httpClient = &http.Client{Timeout: 15 * time.Second}

// uuidSystemAPIURL is the subscription API queried in "search" name access mode.
const uuidSystemAPIURL = "https://stiper.im/api/v1/internal/uuid-system"

// resolveAPIToken returns the bearer token for the UUID system API.
// The UUID_SYSTEM_TOKEN environment variable takes precedence over
// NameAccess.APIToken, so the secret does not have to be stored in the config.
func resolveAPIToken(apiToken string) string {
	if token := os.Getenv("UUID_SYSTEM_TOKEN"); token != "" {
		return token
	}
	return apiToken
}

// uuidSystemRequest is the body of POST /internal/uuid-system. PlanID is
// optional: when NameAccess.PlanId is configured, the API restricts the
// lookup to that plan (used when each plan maps to its own backend server);
// when it is empty, the API resolves the account's currently active plan from
// its bound UUID and returns it as data.planId.
type uuidSystemRequest struct {
	Name   string `json:"name"`
	UUID   string `json:"uuid"`
	PlanID string `json:"planId,omitempty"`
}

// subscriptionResult is the outcome of queryPlayerSubscription.
type subscriptionResult struct {
	allowed             bool
	needBindQQ          bool
	needBindEmailAfdian bool   // true when the API reports NOT_BIND_EMAIL_AFDIAN
	bindingMessage      string // optional human-readable reason from the API for binding prompts
	bindingConflict     bool
	apiErr              string // API error type for operator diagnostics
	planID              string // the plan resolved by the API
	limits              *trafficLimits
}

// sendLoginDisconnect sends a clientbound Login Disconnect packet (0x00) with
// the given JSON chat message; the caller is responsible for closing the
// connection afterwards.
func sendLoginDisconnect(conn net.Conn, chatJSON []byte) error {
	b := buf.New()
	b.Reset(mcprotocol.MaxVarIntLen)
	b.WriteByte(0)
	mcprotocol.VarInt(len(chatJSON)).WriteToBuffer(b)
	err := mcprotocol.Conn{Writer: common.UnwrapWriter(conn)}.WriteVectorizedPacket(b, chatJSON)
	b.Release()
	return err
}

// bufferedServerConn wraps a net.Conn with a bytes.Buffer so that
// already-read data can be replayed before reading from the real connection.
type bufferedServerConn struct {
	net.Conn
	buf *bytes.Buffer
}

func (b *bufferedServerConn) Read(p []byte) (int, error) {
	if b.buf.Len() > 0 {
		return b.buf.Read(p)
	}
	return b.Conn.Read(p)
}

type Outbound struct {
	access sync.RWMutex
	logger *log.Logger
	config *config.Outbound
	router adapter.Router
	dialer network.Dialer

	hostnameAccessLists []set.StringSet
	nameAccessLists     []set.StringSet
	onlineCount         atomic.Int32
}

var (
	_ adapter.Outbound = (*Outbound)(nil)
	_ network.Dialer   = (*Outbound)(nil)
)

func NewOutbound(logger *log.Logger, newConfig *config.Outbound) (*Outbound, error) {
	if newConfig.Minecraft == nil {
		return nil, errors.New("not Minecraft outbound config")
	}
	outbound := &Outbound{
		logger: logger,
		config: newConfig,
	}
	return outbound, nil
}

func (o *Outbound) Name() (name string) {
	o.access.RLock()
	if o.config != nil {
		name = o.config.Name
	}
	o.access.RUnlock()
	return
}

func (o *Outbound) OnlineCount() int32 {
	return o.onlineCount.Load()
}

// Config returns the outbound configuration.
// The returned pointer is only valid while no Reload is in progress.
func (o *Outbound) Config() *config.Outbound {
	return o.config
}

func (o *Outbound) PostInitialize(router adapter.Router, provider adapter.RouteResourceProvider) error {
	var err error
	if o.config.Minecraft.HostnameAccess.Mode != access.DefaultMode {
		o.hostnameAccessLists, err = provider.FindListsByTag(o.config.Minecraft.HostnameAccess.ListTags)
		if err != nil {
			return common.Cause("load access control lists: ", err)
		}
	}
	if o.config.Minecraft.NameAccess.Mode == "search" {
		// Search mode: API is called per-connection, nothing to pre-fetch
	} else if o.config.Minecraft.NameAccess.Mode != access.DefaultMode {
		o.nameAccessLists, err = provider.FindListsByTag(o.config.Minecraft.NameAccess.ListTags)
		if err != nil {
			return common.Cause("load access control lists: ", err)
		}
	}
	if o.config.Minecraft.MotdFavicon == "{DEFAULT_MOTD}" {
		o.config.Minecraft.MotdFavicon = defaultMOTD
	}
	o.config.Minecraft.MotdDescription = strings.NewReplacer(
		"{INFO}", "ZBProxy "+version.Version,
		"{NAME}", o.config.Name,
		"{HOST}", o.config.TargetAddress,
		"{PORT}", strconv.Itoa(int(o.config.TargetPort)),
	).Replace(o.config.Minecraft.MotdDescription)

	if samples := o.config.Minecraft.OnlineCount.Sample; samples != nil {
		var convertedSamples []playerSample
		switch samples := samples.(type) {
		case map[string]any:
			convertedSamples = make([]playerSample, 0, len(samples))
			for uuid, name := range samples {
				convertedSamples = append(convertedSamples, playerSample{
					Name: name.(string),
					ID:   uuid,
				})
			}

		case []any:
			convertedSamples = make([]playerSample, 0, len(samples))
			var u [16]byte
			var dst [36]byte
			for i, sample := range samples {
				// generate random UUID with ZBProxy signature
				fastrand.Read(u[:])
				u[0] = byte(i)
				u[1] = '$'
				u[2] = 'Z'
				u[3] = 'B'
				u[4] = '$'

				// marshal UUID string
				const hexTable = "0123456789abcdef"
				dst[8] = '-'
				dst[13] = '-'
				dst[18] = '-'
				dst[23] = '-'
				for i, x := range [16]byte{
					0, 2, 4, 6,
					9, 11,
					14, 16,
					19, 21,
					24, 26, 28, 30, 32, 34,
				} {
					c := u[i]
					dst[x] = hexTable[c>>4]
					dst[x+1] = hexTable[c&0x0F]
				}

				convertedSamples = append(convertedSamples, playerSample{
					Name: sample.(string),
					ID:   string(dst[:]),
				})
			}

		default:
			return fmt.Errorf("unknown player samples type: %T", samples)
		}
		o.config.Minecraft.OnlineCount.Sample = convertedSamples
	}

	if o.config.Dialer != "" {
		if o.config.SocketOptions != nil {
			return errors.New("socket options are not available when dialer is specified")
		}
		o.dialer, err = provider.FindOutboundByName(o.config.Dialer)
		if err != nil {
			return err
		}
	} else {
		o.dialer = network.NewSystemDialer(o.config.SocketOptions)
	}
	switch o.config.ProxyProtocolVersion {
	case proxyprotocol.VersionUnspecified,
		proxyprotocol.Version1,
		proxyprotocol.Version2:
	default:
		return fmt.Errorf("invalid proxy protocol version: %v", o.config.ProxyProtocolVersion)
	}
	switch o.config.ProxyOptions.Type {
	case "socks", "socks5", "socks4a", "socks4":
		o.dialer = &socks.Client{
			Dialer:  o.dialer,
			Version: o.config.ProxyOptions.Type,
			Network: o.config.ProxyOptions.Network,
			Address: o.config.ProxyOptions.Address,
		}
	}
	o.router = router
	return nil
}

func (o *Outbound) Reload(options adapter.OutboundReloadOptions) error {
	o.access.Lock()
	defer o.access.Unlock()
	o.config = options.Config
	o.hostnameAccessLists = nil
	o.nameAccessLists = nil
	return o.PostInitialize(o.router, &options)
}

func (o *Outbound) connectServer(ctx context.Context, metadata *adapter.Metadata) (net.Conn, error) {
	if metadata.DestinationHostname == "" {
		metadata.DestinationHostname = o.config.TargetAddress
	}
	if metadata.DestinationPort == 0 {
		metadata.DestinationPort = o.config.TargetPort
	}
	destinationAddress := net.JoinHostPort(metadata.DestinationHostname, strconv.FormatUint(uint64(metadata.DestinationPort), 10))
	if !o.config.Minecraft.IgnoreSRVRedirect {
		metadata.SRV = minecraftSRV
	}
	conn, err := adapter.DialContextWithMetadata(o.dialer, ctx, "tcp", destinationAddress, metadata)
	if err != nil {
		return nil, err
	}
	if o.config.ProxyProtocolVersion != proxyprotocol.VersionUnspecified {
		var localAddress netip.AddrPort
		localAddress, err = netip.ParseAddrPort(conn.LocalAddr().String())
		if err != nil {
			conn.Close()
			return nil, common.Cause("failed to parse local address: ", err)
		}
		err = (&proxyprotocol.Header{
			Version:           uint8(o.config.ProxyProtocolVersion),
			Command:           proxyprotocol.CommandProxy,
			TransportProtocol: proxyprotocol.TransportProtocolStream | proxyprotocol.AddressFamilyByAddr(metadata.SourceAddress.Addr()),
			SourceAddress:     metadata.SourceAddress,
		}).WriteHeader(conn, localAddress)
		if err != nil {
			conn.Close()
			return nil, common.Cause("failed to write PROXY protocol header: ", err)
		}
	}
	return conn, nil
}

func (o *Outbound) InjectConnection(ctx context.Context, conn *bufio.CachedConn, metadata *adapter.Metadata) error {
	if metadata.Minecraft == nil {
		return errors.New("require Minecraft metadata")
	}
	if !metadata.Minecraft.Valid() {
		return errors.New("invalid Minecraft protocol")
	}
	o.access.RLock()

	if o.config.Minecraft.HostnameAccess.Mode != access.DefaultMode {
		hostnameClean := metadata.Minecraft.CleanOriginDestination()
		if o.config.Minecraft.HostnameAccess.LowerCase {
			hostnameClean = strings.ToLower(hostnameClean)
		}
		if !access.Check(o.hostnameAccessLists, o.config.Minecraft.HostnameAccess.Mode, hostnameClean) {
			err := common.Cause("hostname "+o.config.Minecraft.HostnameAccess.Mode+
				" mode, request="+url.QueryEscape(hostnameClean)+": ", access.ErrRejected)
			o.access.RUnlock()
			conn.Conn.(*net.TCPConn).SetLinger(0)
			return err
		}
	}
	if metadata.Minecraft.SniffPosition >= 0 {
		conn.Rewind(metadata.Minecraft.SniffPosition)
	}
	switch metadata.Minecraft.NextState {
	case mcprotocol.IntentStatus:
		// skip Status Request packet
		_, err := conn.Peek(2)
		if err != nil {
			o.access.RUnlock()
			return common.Cause("skip status request: ", err)
		}
		if o.config.Minecraft.MotdFavicon == "" && o.config.Minecraft.MotdDescription == "" {
			// directly proxy MOTD from server
			var remoteConn net.Conn
			remoteConn, err = o.connectServer(ctx, metadata)
			if err != nil {
				o.access.RUnlock()
				return common.Cause("request remote MOTD: ", err)
			}
			//remoteConn.(*net.TCPConn).SetLinger(0) // for some reason
			if metadata.Minecraft.RewrittenDestination == "" {
				metadata.Minecraft.RewrittenDestination = metadata.Minecraft.CleanOriginDestination()
			}
			if metadata.Minecraft.RewrittenPort == 0 {
				metadata.Minecraft.RewrittenPort = metadata.Minecraft.OriginPort
			}
			buffer := buf.New()
			buffer.Reset(mcprotocol.MaxVarIntLen)

			hostname := metadata.Minecraft.RewrittenDestination
			if o.config.Minecraft.EnableHostnameRewrite {
				hostname = o.config.Minecraft.RewrittenHostname
				if hostname == "" {
					hostname = o.config.TargetAddress
				}
			} else if hostname == "" {
				hostname = metadata.Minecraft.CleanOriginDestination()
			}
			if !o.config.Minecraft.IgnoreFMLSuffix && metadata.Minecraft.IsFML() {
				hostname += "\x00" + metadata.Minecraft.FMLMarkup()
			}
			port := metadata.Minecraft.RewrittenPort
			if port <= 0 {
				port = metadata.Minecraft.OriginPort
			}
			// construct handshake packet
			buffer.WriteByte(0) // Server bound : Handshake
			mcprotocol.VarInt(metadata.Minecraft.ProtocolVersion).WriteToBuffer(buffer)
			mcprotocol.WriteString(buffer, hostname)
			binary.BigEndian.PutUint16(buffer.Extend(2), port)
			buffer.WriteByte(mcprotocol.IntentStatus)
			mcprotocol.AppendPacketLength(buffer, buffer.Len())
			// construct status packet
			buffer.WriteByte(1)
			buffer.WriteByte(0)
			// send 2 packets in 1 write call
			_, err = remoteConn.Write(buffer.Bytes())
			buffer.Release()
			if err != nil {
				o.access.RUnlock()
				return common.Cause("request remote MOTD: ", err)
			}
			o.access.RUnlock()
			return bufio.CopyConn(remoteConn, conn)
		} else {
			motd := generateMOTD(metadata.Minecraft.ProtocolVersion, o.config, &o.onlineCount)
			buffer := buf.New()
			buffer.Reset(mcprotocol.MaxVarIntLen)
			buffer.WriteByte(0) // Client bound : Status Response
			mcprotocol.VarInt(len(motd)).WriteToBuffer(buffer)
			clientMC := mcprotocol.Conn{
				Reader: conn,
				Writer: common.UnwrapWriter(conn), // unwrap to make writev syscall possible
				Conn:   conn,
			}
			err = clientMC.WriteVectorizedPacket(buffer, motd)
			if err != nil {
				o.access.RUnlock()
				buffer.Release()
				return common.Cause("respond MOTD: ", err)
			}

			switch o.config.Minecraft.PingMode {
			case pingModeDisconnect:
				// do nothing and disconnect
			case pingMode0ms:
				buffer.WriteByte(1)  // Client bound : Ping Response
				buffer.WriteZeroN(8) // size of int64 timestamp
				err = clientMC.WritePacket(buffer)
				buffer.Release()
				if err != nil {
					o.access.RUnlock()
					return common.Cause("respond 0ms ping: ", err)
				}
			default:
				err = clientMC.ReadLimitedPacket(buffer, 9)
				if err != nil {
					o.access.RUnlock()
					buffer.Release()
					return common.Cause("read ping request: ", err)
				}
				err = clientMC.WritePacket(buffer)
				buffer.Release()
				if err != nil {
					o.access.RUnlock()
					return common.Cause("respond ping request: ", err)
				}
			}
			o.logger.Info().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).Msg("Responded MOTD")
			o.access.RUnlock()
			return nil
		}

	case mcprotocol.IntentLogin:
		var (
			resolvedPlanID string
			planLimits     *trafficLimits
			accountUUID    string
		)
		buffer := buf.New()
		buffer.Reset(mcprotocol.MaxVarIntLen)
		if o.config.Minecraft.NameAccess.Mode == "search" {
			if o.config.Minecraft.NameAccess.SearchParam == "planId" {
				name := metadata.Minecraft.PlayerName
				uuidStr := fmt.Sprintf("%x", metadata.Minecraft.UUID)
				// When client does not provide UUID (pre-1.19 or hasUUID=false),
				// fetch it from Mojang API using the player name.
				if uuidStr == "00000000000000000000000000000000" {
					o.logger.Warn().Str("player", name).Msg("Player UUID not provided by client, fetching from Mojang")
					var mojangErr error
					uuidStr, mojangErr = fetchUUIDFromMojang(o.logger, name)
					if mojangErr != nil {
						o.access.RUnlock()
						buffer.Release()
						return common.Cause("fetch UUID from Mojang: ", mojangErr)
					}
				}
				accountUUID = uuidStr
				subscription, err := queryPlayerSubscription(o.logger, name, uuidStr, o.config.Minecraft.NameAccess.PlanId, o.config.Minecraft.NameAccess.APIToken)
				if err != nil || subscription == nil || subscription.apiErr != "" {
					o.access.RUnlock()
					errorType := ""
					if subscription != nil {
						errorType = subscription.apiErr
					}
					if errorType == "" && err != nil {
						// Keep the on-screen error type non-empty: when the API is
						// unreachable or returns a non-JSON body (for example the SPA
						// index.html fallback for a missing route), the player only
						// sees "unknown error" and a screenshot tells us nothing.
						switch {
						case strings.Contains(err.Error(), "token is not configured"):
							errorType = "API_TOKEN_MISSING"
						case strings.Contains(err.Error(), "unmarshal json"):
							errorType = "API_INVALID_RESPONSE"
						default:
							errorType = "API_UNAVAILABLE"
						}
					}
					msg, marshalErr := generateUnknownErrorMessage(o.config, metadata.Minecraft.PlayerName, errorType).MarshalJSON()
					if marshalErr != nil {
						buffer.Release()
						return common.Cause("generate unknown error message: ", marshalErr)
					}
					buffer.WriteByte(0)
					mcprotocol.VarInt(len(msg)).WriteToBuffer(buffer)
					writeErr := mcprotocol.Conn{Writer: common.UnwrapWriter(conn)}.WriteVectorizedPacket(buffer, msg)
					buffer.Release()
					if writeErr != nil {
						return common.Cause("send unknown error kick packet: ", writeErr)
					}
					o.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
						Str("player", metadata.Minecraft.PlayerName).Str("api_error", errorType).Err(err).
						Msg("Kicked by subscription API error")
					conn.Conn.(*net.TCPConn).SetLinger(10)
					return nil
				}
				if !subscription.allowed {
					var msg []byte
					switch {
					case subscription.bindingConflict:
						msg, err = generateBindingConflictMessage(o.config, metadata.Minecraft.PlayerName).MarshalJSON()
					case subscription.needBindQQ:
						msg, err = generatePlayerNotBoundQQ(o.config, metadata.Minecraft.PlayerName, subscription.bindingMessage).MarshalJSON()
					case subscription.needBindEmailAfdian:
						msg, err = generatePlayerNotBoundEmailAfdian(o.config, metadata.Minecraft.PlayerName, subscription.bindingMessage).MarshalJSON()
					default:
						msg, err = generateKickMessage(o.config, metadata.Minecraft.PlayerName).MarshalJSON()
					}
					if err != nil {
						o.access.RUnlock()
						buffer.Release()
						return common.Cause("generate kick message: ", err)
					}
					buffer.WriteByte(0)
					mcprotocol.VarInt(len(msg)).WriteToBuffer(buffer)
					err = mcprotocol.Conn{Writer: common.UnwrapWriter(conn)}.WriteVectorizedPacket(buffer, msg)
					if err != nil {
						o.access.RUnlock()
						buffer.Release()
						return common.Cause("send kick packet: ", err)
					}
					o.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
						Str("player", metadata.Minecraft.PlayerName).Msg("Kicked by subscription check")
					o.access.RUnlock()
					conn.Conn.(*net.TCPConn).SetLinger(10)
					buffer.Release()
					return nil
				}
				resolvedPlanID = subscription.planID
				planLimits = subscription.limits
			}
		} else if o.config.Minecraft.NameAccess.Mode != access.DefaultMode {
			name := metadata.Minecraft.PlayerName
			if o.config.Minecraft.NameAccess.LowerCase {
				name = strings.ToLower(metadata.Minecraft.PlayerName)
			}
			if !access.Check(o.nameAccessLists, o.config.Minecraft.NameAccess.Mode, name) {
				msg, err := generateKickMessage(o.config, metadata.Minecraft.PlayerName).MarshalJSON()
				if err != nil { // almost impossible
					o.access.RUnlock()
					buffer.Release()
					return common.Cause("generate kick message: ", err)
				}
				buffer.WriteByte(0) // Client bound : Disconnect (login)
				mcprotocol.VarInt(len(msg)).WriteToBuffer(buffer)
				err = mcprotocol.Conn{Writer: common.UnwrapWriter(conn)}.WriteVectorizedPacket(buffer, msg)
				if err != nil {
					o.access.RUnlock()
					buffer.Release()
					return common.Cause("send kick packet: ", err)
				}
				o.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
					Str("player", metadata.Minecraft.PlayerName).Msg("Kicked by name access control")
				o.access.RUnlock()
				conn.Conn.(*net.TCPConn).SetLinger(10)
				buffer.Release()
				return nil
			}
		}
		if o.config.Minecraft.OnlineCount.EnableMaxLimit &&
			o.config.Minecraft.OnlineCount.Max <= o.onlineCount.Load() {
			msg, err := generatePlayerNumberLimitExceededMessage(o.config, metadata.Minecraft.PlayerName).MarshalJSON()
			if err != nil {
				o.access.RUnlock()
				buffer.Release()
				return common.Cause("generate player number limit exceeded packet: ", err)
			}
			buffer.WriteByte(0)
			mcprotocol.VarInt(len(msg)).WriteToBuffer(buffer)
			err = mcprotocol.Conn{Writer: common.UnwrapWriter(conn)}.WriteVectorizedPacket(buffer, msg)
			if err != nil {
				o.access.RUnlock()
				buffer.Release()
				return common.Cause("send player number limit exceeded packet: ", err)
			}
			o.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
				Str("player", metadata.Minecraft.PlayerName).Msg("Kicked by player number limiter")
			o.access.RUnlock()
			conn.Conn.(*net.TCPConn).SetLinger(10)
			buffer.Release()
			return nil
		}

		// Traffic quota of the current cycle is already exhausted: refuse the
		// login and tell the player to upgrade instead of letting them join.
		// (Reached again with the same message on the next login attempt.)
		trafficConfig := resolveTrafficConfig(o.config)
		if planLimits != nil && planLimits.TrafficLimitBytes > 0 &&
			planLimits.TrafficUsedBytes >= planLimits.TrafficLimitBytes {
			msg, marshalErr := generateTrafficExhaustedMessage(o.config, metadata.Minecraft.PlayerName, trafficConfig.quotaExceededMessage).MarshalJSON()
			if marshalErr != nil {
				o.access.RUnlock()
				buffer.Release()
				return common.Cause("generate traffic exhausted message: ", marshalErr)
			}
			if writeErr := sendLoginDisconnect(conn, msg); writeErr != nil {
				o.access.RUnlock()
				buffer.Release()
				return common.Cause("send traffic exhausted packet: ", writeErr)
			}
			o.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
				Str("player", metadata.Minecraft.PlayerName).Str("planId", resolvedPlanID).
				Int64("usedBytes", planLimits.TrafficUsedBytes).Int64("limitBytes", planLimits.TrafficLimitBytes).
				Msg("Kicked by traffic quota")
			o.access.RUnlock()
			conn.Conn.(*net.TCPConn).SetLinger(10)
			buffer.Release()
			return nil
		}

		serverConn, err := o.connectServer(ctx, metadata)
		if err != nil {
			o.access.RUnlock()
			buffer.Release()
			return common.Cause("connect server: ", err)
		}
		hostname := metadata.Minecraft.RewrittenDestination
		if o.config.Minecraft.EnableHostnameRewrite {
			hostname = o.config.Minecraft.RewrittenHostname
			if hostname == "" {
				hostname = o.config.TargetAddress
			}
		} else if hostname == "" {
			hostname = metadata.Minecraft.CleanOriginDestination()
		}
		if !o.config.Minecraft.IgnoreFMLSuffix && metadata.Minecraft.IsFML() {
			hostname += "\x00" + metadata.Minecraft.FMLMarkup()
		}
		port := metadata.Minecraft.RewrittenPort
		if port <= 0 {
			port = metadata.Minecraft.OriginPort
		}
		// construct handshake packet
		buffer.WriteByte(0) // Server bound : Handshake
		mcprotocol.VarInt(metadata.Minecraft.ProtocolVersion).WriteToBuffer(buffer)
		mcprotocol.WriteString(buffer, hostname)
		binary.BigEndian.PutUint16(buffer.Extend(2), port)
		buffer.WriteByte(mcprotocol.IntentLogin)
		mcprotocol.AppendPacketLength(buffer, buffer.Len())
		// write handshake and login packet
		cache := conn.Cache()
		vector := net.Buffers{buffer.Bytes(), cache.Bytes()}
		_, err = vector.WriteTo(serverConn)
		buffer.Release()
		if err != nil {
			o.access.RUnlock()
			serverConn.Close()
			return common.Cause("server handshake: ", err)
		}
		cache.Advance(cache.Len()) // all written
		o.logger.Info().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
			Str("player", metadata.Minecraft.PlayerName).Msg("Created Minecraft connection")
		outboundConfig := o.config // capture before releasing lock
		o.access.RUnlock()

		// Read the first packet from server to detect ban disconnect.
		// If the backend is silent (timeout) or closed (EOF), disconnect the
		// player right away instead of falling into CopyConn and hanging
		// the login indefinitely.
		firstPacketRaw, readPacketErr := readServerFirstPacket(serverConn)
		if readPacketErr != nil {
			serverConn.Close()
			o.logger.Warn().Str("id", metadata.ConnectionID).Str("player", metadata.Minecraft.PlayerName).
				Err(readPacketErr).Msg("Server did not respond after login handshake, disconnecting")
			return common.Cause("read first server packet: ", readPacketErr)
		}
		// Parse packet ID from the packet content (after VarInt length prefix)
		packetID, _, idErr := mcprotocol.ReadVarIntFrom(bytes.NewReader(firstPacketRaw.content))
		if idErr == nil && packetID == 0x00 { // Login Disconnect
			o.handleServerDisconnect(firstPacketRaw, outboundConfig, metadata, serverConn, conn)
			o.onlineCount.Add(-1)
			return nil
		}
		// Not a disconnect — wrap serverConn so CopyConn replays the already-read packet
		serverConn = &bufferedServerConn{
			Conn: serverConn,
			buf:  bytes.NewBuffer(append(firstPacketRaw.lengthBytes, firstPacketRaw.content...)),
		}

		// Apply the plan's traffic quota and bandwidth limit when the API
		// returned limits. The account state is shared by all concurrent
		// connections of the same UUID on this process.
		if planLimits != nil && accountUUID != "" &&
			(planLimits.BandwidthMbps > 0 || planLimits.TrafficLimitBytes > 0) {
			account := acquireTrafficAccount(accountUUID, resolvedPlanID, planLimits,
				trafficConfig, o.logger, metadata.Minecraft.PlayerName, o.config.Name)
			if account.exhausted() {
				releaseTrafficAccount(account)
				msg, marshalErr := generateTrafficExhaustedMessage(o.config, metadata.Minecraft.PlayerName, trafficConfig.quotaExceededMessage).MarshalJSON()
				if marshalErr != nil {
					serverConn.Close()
					return common.Cause("generate traffic exhausted message: ", marshalErr)
				}
				if writeErr := sendLoginDisconnect(conn, msg); writeErr != nil {
					serverConn.Close()
					return common.Cause("send traffic exhausted packet: ", writeErr)
				}
				o.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", o.config.Name).
					Str("player", metadata.Minecraft.PlayerName).Str("planId", resolvedPlanID).
					Msg("Kicked by local traffic quota state")
				serverConn.Close()
				conn.Conn.(*net.TCPConn).SetLinger(10)
				return nil
			}

			// Usage can only be reported when the traffic limit is finite and
			// the API token is available; bandwidth limiting still works without it.
			var session *trafficSession
			if planLimits.TrafficLimitBytes > 0 && trafficConfig.token != "" {
				session = newTrafficSession(account, trafficConfig, accountUUID, resolvedPlanID,
					metadata.Minecraft.PlayerName, o.config.Name, o.logger)
				session.start()
			}

			// Login bytes are fully consumed from the sniff cache at this point,
			// so drop the CachedConn wrapper (leaving its buffer cache intact would
			// bypass counting/limiting) and relay on the raw client connection.
			clientRaw := conn.Conn
			conn.Release()
			clientTrafficConn := &trafficConn{Conn: clientRaw, account: account, session: session}
			serverTrafficConn := &trafficConn{Conn: serverConn, account: account, session: session}
			o.onlineCount.Add(1)
			err = bufio.CopyConn(serverTrafficConn, clientTrafficConn)
			if session != nil {
				session.close()
			}
			releaseTrafficAccount(account)
			o.onlineCount.Add(-1)
			return err
		}

		o.onlineCount.Add(1)
		err = bufio.CopyConn(serverConn, conn)
		o.onlineCount.Add(-1)
		return err

	case mcprotocol.IntentTransfer:
		// TODO: Minecraft transfer support
		o.access.RUnlock()
		conn.Conn.(*net.TCPConn).SetLinger(0)
		return conn.Close()

	default:
		o.access.RUnlock()
		return fmt.Errorf("unknown intent: %d", metadata.Minecraft.NextState)
	}
}

func (o *Outbound) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, adapter.ErrInjectionRequired
}

// uuidSystemAPIResponse is the JSON structure returned by the UUID system API.
// The API returns numeric codes for normal outcomes (200, 403) and string codes
// for errors ("404", "409", ...), so Code is decoded by jsonCode to accept both.
type uuidSystemAPIResponse struct {
	Code    jsonCode        `json:"code"`
	Error   string          `json:"error,omitempty"`   // error type when code is not 200
	Message string          `json:"message,omitempty"` // human-readable reason, e.g. for 403 binding errors
	Data    *uuidSystemData `json:"data,omitempty"`
}

// uuidSystemData is the success payload of the UUID system API.
type uuidSystemData struct {
	Name        string         `json:"name"`
	UUID        string         `json:"uuid"`
	PlanID      string         `json:"planId"`
	ExpiredTime string         `json:"expiredTime"` // Unix timestamp in milliseconds (string)
	IsTrial     bool           `json:"isTrial"`
	NeedsSync   bool           `json:"needsSync"` // true when the plan is still matched by legacy player name only
	Limits      *trafficLimits `json:"limits,omitempty"`
}

// jsonCode decodes an API code that may be either a JSON number or a JSON string.
type jsonCode int

func (c *jsonCode) UnmarshalJSON(raw []byte) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid string code %q: %w", value, err)
		}
		*c = jsonCode(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*c = jsonCode(n)
	return nil
}

// mojangProfileResponse is the JSON structure returned by the Mojang API.
type mojangProfileResponse struct {
	ID   string `json:"id"`   // UUID without dashes
	Name string `json:"name"` // player name
}

// fetchUUIDFromMojang fetches the player's UUID from the Mojang API.
// Returns the UUID string without dashes (32 hex chars).
func fetchUUIDFromMojang(logger *log.Logger, name string) (string, error) {
	apiURL := "https://api.mojang.com/users/profiles/minecraft/" + url.PathEscape(name)

	logger.Info().Str("name", name).Msg("Fetching UUID from Mojang API")

	resp, err := httpClient.Get(apiURL)
	if err != nil {
		return "", fmt.Errorf("http get: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent {
		return "", fmt.Errorf("player not found at Mojang: %s", name)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("unexpected HTTP status %s: %s", resp.Status, string(body))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read body: %w", err)
	}

	logger.Info().Str("body", string(body)).Msg("Mojang API response")

	var profile mojangProfileResponse
	err = json.Unmarshal(body, &profile)
	if err != nil {
		return "", fmt.Errorf("unmarshal json: %w", err)
	}

	if profile.ID == "" {
		return "", fmt.Errorf("Mojang returned empty UUID for %s", name)
	}

	return profile.ID, nil
}

// serverFirstPacket holds the raw bytes of the first packet read from a server connection.
type serverFirstPacket struct {
	lengthBytes []byte // Raw VarInt length prefix bytes
	content     []byte // Packet content (packet ID + data)
}

// serverFirstPacketTimeout bounds the wait for the backend's first packet
// after the login handshake. A backend that accepts the TCP connection but
// never responds should not hang the player's login forever.
const serverFirstPacketTimeout = 15 * time.Second

// readServerFirstPacket reads exactly one Minecraft packet from conn and returns its raw bytes.
func readServerFirstPacket(conn net.Conn) (*serverFirstPacket, error) {
	_ = conn.SetReadDeadline(time.Now().Add(serverFirstPacketTimeout))
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	var lengthBuf []byte
	for i := 0; i < 5; i++ {
		b := make([]byte, 1)
		if _, err := io.ReadFull(conn, b); err != nil {
			return nil, err
		}
		lengthBuf = append(lengthBuf, b[0])
		if b[0]&0x80 == 0 {
			break
		}
	}
	length, _, err := mcprotocol.ReadVarIntFrom(bytes.NewReader(lengthBuf))
	if err != nil {
		return nil, err
	}
	content := make([]byte, length)
	if _, err = io.ReadFull(conn, content); err != nil {
		return nil, err
	}
	return &serverFirstPacket{lengthBytes: lengthBuf, content: content}, nil
}

// handleServerDisconnect processes a server disconnect (packet ID 0x00).
// If the disconnect message indicates a ban, it calls the ban API and sends
// a custom kick message to the client. Otherwise it forwards the original packet.
func (o *Outbound) handleServerDisconnect(pkt *serverFirstPacket, config *config.Outbound, metadata *adapter.Metadata, serverConn net.Conn, clientConn net.Conn) {
	// Parse packet ID and skip it
	packetID, idLen, _ := mcprotocol.ReadVarIntFrom(bytes.NewReader(pkt.content))
	if packetID != 0x00 {
		// Not a disconnect, shouldn't reach here
		clientConn.Close()
		serverConn.Close()
		return
	}
	remaining := pkt.content[idLen:]

	// Parse the JSON Chat message in the disconnect packet
	msgLen, msgLenRead, _ := mcprotocol.ReadVarIntFrom(bytes.NewReader(remaining))
	var msg mcprotocol.Message
	isBan := false
	n := int(msgLen)
	nRead := int(msgLenRead)
	if n > 0 && n <= len(remaining)-nRead {
		msgBytes := remaining[nRead : nRead+n]
		if err := json.Unmarshal(msgBytes, &msg); err == nil && isBanMessage(&msg) {
			isBan = true
			// Send custom ban message to client
			msg = generateBanKickMessage(config, metadata.Minecraft.PlayerName)
		}
	}

	if isBan {
		// Send modified disconnect packet
		msgJSON, _ := msg.MarshalJSON()
		newBuf := buf.New()
		newBuf.Reset(mcprotocol.MaxVarIntLen)
		mcprotocol.VarInt(0x00).WriteToBuffer(newBuf)
		mcprotocol.WriteString(newBuf, string(msgJSON))
		clientMC := mcprotocol.Conn{Writer: common.UnwrapWriter(clientConn)}
		_ = clientMC.WritePacket(newBuf)
		newBuf.Release()
	} else {
		// Forward original disconnect as-is
		raw := append(pkt.lengthBytes, pkt.content...)
		_, _ = clientConn.Write(raw)
	}
	serverConn.Close()
	clientConn.Close()
}

// isBanMessage checks whether a Minecraft Chat message indicates a ban.
func isBanMessage(msg *mcprotocol.Message) bool {
	raw, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(raw))
	return strings.Contains(lower, "banned") ||
		strings.Contains(lower, "ban") ||
		strings.Contains(lower, "suspended") ||
		strings.Contains(lower, "your account")
}

// applyForbiddenSubscription classifies a code-403 response (HTTP 200) from
// the UUID system API into the binding prompt shown to the player:
//   - NOT_BIND_QQ           → needBindQQ
//   - NOT_BIND_EMAIL_AFDIAN → needBindEmailAfdian
//   - empty or unknown error → needBindQQ (backward compatible)
//
// The API message is kept as-is; the kick message generators fall back to the
// built-in defaults when it is empty.
func applyForbiddenSubscription(result *subscriptionResult, apiResp *uuidSystemAPIResponse) {
	result.bindingMessage = apiResp.Message
	switch apiResp.Error {
	case "NOT_BIND_EMAIL_AFDIAN":
		result.needBindEmailAfdian = true
	case "NOT_BIND_QQ", "":
		result.needBindQQ = true
	default:
		result.needBindQQ = true
	}
}

// queryPlayerSubscription queries the UUID system API to check a player's
// subscription status and fetch the resolved plan's traffic/bandwidth limits.
// Returns:
//   - allowed: true if the player is allowed to connect
//   - needBindQQ: the account that owns the plan has not bound QQ (use generatePlayerNotBoundQQ)
//   - needBindEmailAfdian: the account has not bound an email address or Afdian account
//     (use generatePlayerNotBoundEmailAfdian)
//   - bindingMessage: optional human-readable reason from the API for binding prompts
//   - bindingConflict: the UUID or legacy name resolves to more than one site account
//     (use generateBindingConflictMessage)
//   - apiErr: API error type for operator diagnostics; empty means "no plan / not bound"
//   - planID: the plan resolved by the API, used for plan-usage reports
//   - limits: the resolved plan's quota/bandwidth; nil when the API does not return it
//
// The request carries the player name and UUID, plus the configured
// NameAccess.PlanId when it is set: the API then only matches that plan
// (allowing one outbound per plan-specific backend). When PlanId is empty the
// API resolves the account's currently active plan by UUID and returns it as
// data.planId; older plans still matched by legacy player name are allowed in
// with data.needsSync=true.
//
// The bearer token is read from the UUID_SYSTEM_TOKEN environment variable first,
// then from NameAccess.APIToken in the config, so the secret does not have to be
// hard-coded in the source file.
func queryPlayerSubscription(logger *log.Logger, name, uuid, planID, apiToken string) (*subscriptionResult, error) {
	token := resolveAPIToken(apiToken)
	if token == "" {
		return nil, errors.New("UUID system API token is not configured: set NameAccess.APIToken in the config or UUID_SYSTEM_TOKEN in the environment")
	}

	payload, err := json.Marshal(uuidSystemRequest{
		Name:   name,
		UUID:   uuid,
		PlanID: planID,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal request body: %w", err)
	}

	logger.Info().Str("name", name).Str("uuid", uuid).Str("planId", planID).Msg("Querying UUID system API")

	req, err := http.NewRequest(http.MethodPost, uuidSystemAPIURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http post: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		logger.Warn().Str("status", resp.Status).Str("body", string(body)).Msg("UUID system API returned non-200")
	}

	var apiResp uuidSystemAPIResponse
	if err = json.Unmarshal(body, &apiResp); err != nil {
		return nil, fmt.Errorf("unmarshal json (HTTP %s): %w: %s", resp.Status, err, string(body))
	}

	logger.Info().Str("status", resp.Status).Str("body", string(body)).Msg("UUID system API response")

	result := &subscriptionResult{}
	switch int(apiResp.Code) {
	case 200:
		if apiResp.Data == nil {
			return nil, fmt.Errorf("missing data in API response")
		}
		expiredMs, parseErr := strconv.ParseInt(apiResp.Data.ExpiredTime, 10, 64)
		if parseErr != nil {
			return nil, fmt.Errorf("parse expiredTime: %w", parseErr)
		}
		nowUnix := time.Now().Unix()
		expiredUnix := expiredMs / 1000
		logger.Info().Int64("now", nowUnix).Int64("expiredTime", expiredUnix).Msg("Subscription expiry check")
		if apiResp.Data.NeedsSync {
			// Legacy plan matched by player name only. The player is allowed in,
			// but should sync the Minecraft account on the website so the plan
			// switches to UUID-based binding.
			logger.Warn().Str("player", name).Msg("Subscription still bound by legacy player name; the player should sync the account on the website")
		}
		if nowUnix >= expiredUnix {
			return result, nil // expired → kick with generateKickMessage
		}
		result.allowed = true
		result.planID = apiResp.Data.PlanID
		result.limits = apiResp.Data.Limits
		return result, nil

	case 403:
		// HTTP 200 with code 403: the account that owns the plan is missing a
		// required binding. error tells which one (NOT_BIND_QQ /
		// NOT_BIND_EMAIL_AFDIAN); empty or unknown errors keep the old behavior
		// (QQ prompt) for backward compatibility.
		if apiResp.Error != "" && apiResp.Error != "NOT_BIND_QQ" && apiResp.Error != "NOT_BIND_EMAIL_AFDIAN" {
			logger.Warn().Str("player", name).Str("error", apiResp.Error).Str("message", apiResp.Message).
				Msg("Unknown UUID system API 403 error, using QQ binding prompt")
		}
		applyForbiddenSubscription(result, &apiResp)
		return result, nil

	case 409:
		// AMBIGUOUS_BINDING / ACCOUNT_OWNER_MISMATCH (HTTP 409) → kick with
		// generateBindingConflictMessage. Return an empty apiErr so the caller
		// reaches the "not allowed" branch instead of the generic error kick.
		result.bindingConflict = true
		return result, nil

	case 404:
		// NOT_BIND_UUID → generic "no permission / expired" kick (also covers
		// a player whose plan does not match the configured NameAccess.PlanId).
		// INVALID_PLAN_ID means the configured plan id does not exist.
		if apiResp.Error == "INVALID_PLAN_ID" {
			result.apiErr = apiResp.Error
		}
		return result, nil

	default:
		if apiResp.Error != "" {
			result.apiErr = apiResp.Error
			return result, fmt.Errorf("API returned code %d: %s", int(apiResp.Code), apiResp.Error)
		}
		return nil, fmt.Errorf("API returned unexpected code %d (HTTP %s)", int(apiResp.Code), resp.Status)
	}
}
