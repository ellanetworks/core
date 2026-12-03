// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import ellaraft "github.com/ellanetworks/core/internal/raft"

type Option func(*options)

type options struct {
	raft        []ellaraft.ManagerOption
	clusterKeys ClusterKeys
}

func WithRaftOptions(opts ...ellaraft.ManagerOption) Option {
	return func(o *options) {
		o.raft = append(o.raft, opts...)
	}
}

func WithClusterKeys(keys ClusterKeys) Option {
	return func(o *options) {
		o.clusterKeys = keys
	}
}

func collectOptions(opts []Option) options {
	var o options

	for _, opt := range opts {
		opt(&o)
	}

	return o
}
