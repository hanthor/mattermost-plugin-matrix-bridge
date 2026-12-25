// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useState} from 'react';
import {useSelector} from 'react-redux';

import {getCurrentChannelId} from 'mattermost-redux/selectors/entities/channels';

import BridgePanelView from './view';

import {api} from '@/api';
import type {ChannelStatus, Claim, LinkCode, Me, RoomMember} from '@/api';

const message = (err: unknown) => (err instanceof Error ? err.message : String(err));

// BridgePanel is the right-hand sidebar: what the current channel is bridged
// to and how the signed-in person appears in Matrix.
const BridgePanel = () => {
    const channelId = useSelector(getCurrentChannelId);
    const [me, setMe] = useState<Me | null>(null);
    const [channel, setChannel] = useState<ChannelStatus | null>(null);
    const [members, setMembers] = useState<RoomMember[]>([]);
    const [error, setError] = useState('');
    const [claim, setClaim] = useState<Claim | null>(null);
    const [linkCode, setLinkCode] = useState<LinkCode | null>(null);
    const [callURL, setCallURL] = useState('');
    const [callNote, setCallNote] = useState('');
    const [busy, setBusy] = useState(false);

    const loadMe = useCallback(async () => {
        try {
            setMe(await api.me());
        } catch (err) {
            setError(message(err));
        }
    }, []);

    useEffect(() => {
        loadMe();
    }, [loadMe]);

    useEffect(() => {
        let cancelled = false;
        setChannel(null);
        setCallURL('');
        if (!channelId) {
            return undefined;
        }
        setMembers([]);
        api.channel(channelId).then((status) => {
            if (!cancelled) {
                setChannel(status);
            }
            if (status.mapped) {
                api.members(channelId).then((res) => {
                    if (!cancelled) {
                        setMembers(res.members);
                    }
                }).catch(() => {
                    // The list is a convenience; the panel works without it.
                });
            }
        }).catch((err) => {
            if (!cancelled) {
                setError(message(err));
            }
        });
        return () => {
            cancelled = true;
        };
    }, [channelId]);

    const run = async (fn: () => Promise<void>) => {
        setBusy(true);
        setError('');
        try {
            await fn();
        } catch (err) {
            setError(message(err));
        } finally {
            setBusy(false);
        }
    };

    return (
        <BridgePanelView
            me={me}
            channel={channel}
            members={members}
            error={error}
            claim={claim}
            linkCode={linkCode}
            callURL={callURL}
            callNote={callNote}
            busy={busy}
            onClaim={() => run(async () => {
                setClaim(await api.claim());
                await loadMe();
            })}
            onStartLink={() => run(async () => {
                setLinkCode(await api.startLink());
            })}
            onUnlink={() => run(async () => {
                await api.unlink();
                setLinkCode(null);
                await loadMe();
            })}
            onBridge={() => run(async () => {
                await api.bridge(channelId);
                setChannel(await api.channel(channelId));
            })}
            onStartCall={() => run(async () => {
                const res = await api.startCall(channelId, '');
                setCallURL(res.join_url);
                setCallNote(res.note || '');
            })}
        />
    );
};

export default BridgePanel;
