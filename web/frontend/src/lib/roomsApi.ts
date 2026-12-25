import { request, requestJSON, type FloodScope, type RepeaterRegion } from "@/lib/configApi";

// A room server this node hosts, not a remote one a companion joins.
export interface ConfigRoom {
  id: number;
  name: string;
  pubkey: string;
  latitude: number | null;
  longitude: number | null;
  advertInterval: number | null;
  floodAdvertInterval: number | null;
  pathHashSize: number | null;
  multiAcks: number | null;
  ownerInfo: string;
  adminPasswordSet: boolean;
  guestPasswordSet: boolean;
  allowReadOnly: boolean;
  keepPosts: number | null;
  regions: RepeaterRegion[];
  homeRegion: string; // "*" when none is set
  floodScope: FloodScope;
}

export interface RoomStatus {
  id: number;
  name: string;
  pubkey: string;
  running: boolean;
  problem: string; // why it is not running, "" when it is
  uptimeSecs: number;
  members: number;
  posts: number;
  lastPostAt: string | null;
  postsReceived: number;
  postsPushed: number;
  packetsReceived: number;
  floodTx: number;
  directTx: number;
  floodRx: number;
  directRx: number;
  rxAirSecs: number;
  txAirSecs: number;
  lastSnr: number | null;
  lastRssi: number | null;
  noiseFloor: number | null;
  batteryMv: number | null;
}

export interface RoomPost {
  id: number;
  roomId: number;
  author: string;
  authorName: string;
  own: boolean; // written as the room
  text: string;
  postTimestamp: number;
  receivedAt: string;
}

export interface RoomMember {
  pubkey: string;
  name: string;
  permission: number;
  saved: boolean; // false is forgotten at a restart
  lastSeen: number; // unix seconds, as in the repeater's access list
  syncSince: number;
  unsynced: number; // at most 32
  delivery: "upToDate" | "waiting" | "notHeard" | "stopped";
}

export type RoomEvent =
  | ({ action: "post" } & RoomPost)
  | { action: "postDeleted"; roomId: number; id: number }
  | { action: "members"; roomId: number };

export interface RoomCreateInput {
  name: string;
  adminPassword: string;
  guestPassword: string;
  allowReadOnly: boolean;
  privateKey?: string;
}

// The secrets: null keeps, "" clears (the admin password and key can't be cleared).
export interface RoomInput
  extends Omit<
    ConfigRoom,
    "id" | "pubkey" | "adminPasswordSet" | "guestPasswordSet" | "regions" | "homeRegion" | "floodScope"
  > {
  adminPassword: string | null;
  guestPassword: string | null;
  privateKey: string | null;
}

export interface RoomRegionsInput {
  regions: RepeaterRegion[];
  homeRegion: string;
  floodScope: FloodScope;
}

export const roomsApi = {
  create: (input: RoomCreateInput) => requestJSON<ConfigRoom>("/api/config/rooms", "POST", input),
  update: (id: number, input: RoomInput) => requestJSON<ConfigRoom>(`/api/config/rooms/${id}`, "PUT", input),
  setRegions: (id: number, input: RoomRegionsInput) =>
    requestJSON<ConfigRoom>(`/api/config/rooms/${id}/regions`, "PUT", input),
  remove: (id: number) => request(`/api/config/rooms/${id}`, "DELETE"),

  posts: (id: number, limit: number, before?: number) =>
    requestJSON<RoomPost[]>(
      `/api/rooms/${id}/posts?limit=${limit}${before === undefined ? "" : `&before=${before}`}`,
      "GET",
    ),
  post: (id: number, text: string) => requestJSON<RoomPost>(`/api/rooms/${id}/posts`, "POST", { text }),
  deletePost: (id: number, postId: number) => request(`/api/rooms/${id}/posts/${postId}`, "DELETE"),
  setMember: (id: number, pubkey: string, permission: number) =>
    request(`/api/rooms/${id}/members/${pubkey}`, "PUT", { permission }),
  removeMember: (id: number, pubkey: string) => request(`/api/rooms/${id}/members/${pubkey}`, "DELETE"),
  advert: (id: number, mode: "flood" | "zero-hop") => request(`/api/rooms/${id}/advert`, "POST", { mode }),
  clearStats: (id: number) => request(`/api/rooms/${id}/stats`, "DELETE"),
};

// roomInput is the whole room as stored with its secrets kept, for a section to put its own fields over.
export function roomInput(room: ConfigRoom, change: Partial<RoomInput>): RoomInput {
  return {
    name: room.name,
    latitude: room.latitude,
    longitude: room.longitude,
    advertInterval: room.advertInterval,
    floodAdvertInterval: room.floodAdvertInterval,
    pathHashSize: room.pathHashSize,
    multiAcks: room.multiAcks,
    ownerInfo: room.ownerInfo,
    allowReadOnly: room.allowReadOnly,
    keepPosts: room.keepPosts,
    adminPassword: null,
    guestPassword: null,
    privateKey: null,
    ...change,
  };
}

// The firmware's limits, which it counts in bytes.
export const MAX_POST_BYTES = 151;
export const MAX_OWNER_INFO_BYTES = 119;
const MAX_NAME_BYTES = 31;
const MAX_PASSWORD_BYTES = 15;
// The most waiting posts a member's count goes to.
export const MAX_UNSYNCED = 32;

const utf8 = new TextEncoder();
export const byteLength = (s: string): number => utf8.encode(s).length;

export function roomNameError(name: string): string | null {
  const n = byteLength(name.trim());
  return n > MAX_NAME_BYTES ? `too long: ${n} of ${MAX_NAME_BYTES} bytes` : null;
}

export function passwordError(pw: string): string | null {
  const n = byteLength(pw);
  return n > MAX_PASSWORD_BYTES ? `too long: ${n} of ${MAX_PASSWORD_BYTES} bytes` : null;
}
