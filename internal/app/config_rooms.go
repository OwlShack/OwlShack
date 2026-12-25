package app

import (
	"context"
	"slices"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/store"
)

func roomToConfig(r store.Room) config.RoomConfig {
	return config.RoomConfig{
		ID:                  r.ID,
		Name:                r.Name,
		PrivateKey:          r.PrivateKey,
		Latitude:            r.Latitude,
		Longitude:           r.Longitude,
		AdvertInterval:      r.AdvertInterval,
		FloodAdvertInterval: r.FloodAdvertInterval,
		PathHashSize:        r.PathHashSize,
		MultiAcks:           r.MultiAcks,
		OwnerInfo:           r.OwnerInfo,
		AdminPassword:       r.AdminPassword,
		GuestPassword:       r.GuestPassword,
		AllowReadOnly:       r.AllowReadOnly,
		KeepPosts:           &r.KeepPosts,
		Regions:             regionsToConfig(r.Regions),
		HomeRegion:          r.HomeRegion,
		FloodScope:          config.FloodScope(r.FloodScope),
	}
}

// roomToStore derives the pubkey column from the private key.
func roomToStore(r config.RoomConfig) store.Room {
	pub, _ := config.PubKeyHexFromSeed(r.PrivateKey)
	return store.Room{
		ID:                  r.ID,
		Name:                r.Name,
		PrivateKey:          r.PrivateKey,
		PubKey:              pub,
		Latitude:            r.Latitude,
		Longitude:           r.Longitude,
		AdvertInterval:      r.AdvertInterval,
		FloodAdvertInterval: r.FloodAdvertInterval,
		PathHashSize:        r.PathHashSize,
		MultiAcks:           r.MultiAcks,
		OwnerInfo:           r.OwnerInfo,
		AdminPassword:       r.AdminPassword,
		GuestPassword:       r.GuestPassword,
		AllowReadOnly:       r.AllowReadOnly,
		KeepPosts:           r.KeepPostsOr(),
		Regions:             regionsToStore(r.Regions),
		HomeRegion:          r.HomeRegion,
		FloodScope:          string(r.FloodScope),
	}
}

// writeRooms makes the stored rooms these, each keeping the row (and so the members and posts) with its id, else its key, else its name.
func writeRooms(ctx context.Context, st *store.Store, rooms []config.RoomConfig) error {
	left, err := st.Rooms.List(ctx)
	if err != nil {
		return err
	}
	want := make([]store.Room, len(rooms))
	for i, r := range rooms {
		want[i] = roomToStore(r)
	}
	taken := make([]bool, len(want))
	for _, same := range []func(a, b store.Room) bool{
		func(a, b store.Room) bool { return a.ID == b.ID },
		func(a, b store.Room) bool { return a.PubKey == b.PubKey },
		func(a, b store.Room) bool { return a.Name == b.Name },
	} {
		for i := range want {
			if taken[i] {
				continue
			}
			if j := slices.IndexFunc(left, func(old store.Room) bool { return same(want[i], old) }); j >= 0 {
				want[i].ID, taken[i] = left[j].ID, true
				left = slices.Delete(left, j, j+1)
			}
		}
	}
	// Deleted first, as a new room may take a deleted one's key.
	for _, old := range left {
		if err := st.Rooms.Delete(ctx, old.ID); err != nil {
			return err
		}
	}
	for i := range want {
		write := st.Rooms.Create
		if taken[i] {
			write = st.Rooms.Update
		}
		if err := write(ctx, &want[i]); err != nil {
			return err
		}
	}
	return nil
}

func regionsToConfig(in []store.RepeaterRegion) []config.RepeaterRegion {
	var out []config.RepeaterRegion
	for _, rg := range in {
		out = append(out, config.RepeaterRegion{Name: rg.Name, Parent: rg.Parent, DenyFlood: rg.DenyFlood})
	}
	return out
}

func regionsToStore(in []config.RepeaterRegion) []store.RepeaterRegion {
	var out []store.RepeaterRegion
	for _, rg := range in {
		out = append(out, store.RepeaterRegion{Name: rg.Name, Parent: rg.Parent, DenyFlood: rg.DenyFlood})
	}
	return out
}
