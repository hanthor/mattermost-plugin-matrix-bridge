// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {useSelector} from 'react-redux';

import {getCurrentUser} from 'mattermost-redux/selectors/entities/users';

type CallPost = {
    message?: string;
    props?: Record<string, unknown>;
};

type Props = {
    post: CallPost;
};

// formatDuration renders a call length such as "12 min" or "1 h 5 min".
export function formatDuration(startAt: number, endAt: number): string {
    if (!startAt || !endAt || endAt < startAt) {
        return '';
    }
    const minutes = Math.max(1, Math.round((endAt - startAt) / 60000));
    if (minutes < 60) {
        return `${minutes} min`;
    }
    const hours = Math.floor(minutes / 60);
    const rest = minutes % 60;
    return rest ? `${hours} h ${rest} min` : `${hours} h`;
}

// safeJoinURL only lets http(s) links through: the URL comes from a message
// property that a Matrix user's client influences.
export function safeJoinURL(value: unknown): string {
    return typeof value === 'string' && (/^https?:\/\//i).test(value) ? value : '';
}

type Viewer = {
    id: string;
    username: string;
    first_name?: string;
    last_name?: string;
};

// personalJoinURL fills the viewer's own name into the join address, so that
// Element Call does not have to ask a guest for one.
export function personalJoinURL(template: unknown, viewer?: Viewer): string {
    if (typeof template !== 'string' || !viewer) {
        return '';
    }
    const name = [viewer.first_name, viewer.last_name].filter(Boolean).join(' ') || viewer.username;
    return safeJoinURL(template.
        split('{display_name}').join(encodeURIComponent(name)).
        split('{user_id}').join(encodeURIComponent(viewer.id)));
}

const cardStyle: React.CSSProperties = {
    border: '1px solid rgba(var(--center-channel-color-rgb), 0.16)',
    borderRadius: 8,
    padding: '12px 16px',
    margin: '4px 0',
    maxWidth: 420,
    display: 'flex',
    flexDirection: 'column',
    gap: 6,
};

const buttonStyle: React.CSSProperties = {
    alignSelf: 'flex-start',
    background: 'var(--button-bg)',
    color: 'var(--button-color)',
    borderRadius: 4,
    padding: '6px 14px',
    fontWeight: 600,
    textDecoration: 'none',
};

// MatrixCallCard renders a call that is running, or ran, in a Matrix room.
const MatrixCallCard = ({post}: Props) => {
    const viewer = useSelector(getCurrentUser) as Viewer | undefined;
    const p = post.props || {};
    const endAt = Number(p.end_at) || 0;
    const startAt = Number(p.start_at) || 0;
    const ended = endAt > 0;
    const participants = Array.isArray(p.participants) ? (p.participants as unknown[]).filter((n): n is string => typeof n === 'string') : [];
    const joinURL = personalJoinURL(p.join_template, viewer) || safeJoinURL(p.join_url);
    const elementURL = safeJoinURL(p.element_url);
    const isElementCall = typeof p.join_template === 'string';
    const title = typeof p.title === 'string' && p.title ? p.title : 'Call in Matrix';

    return (
        <div
            className='matrix-call-card'
            data-testid='matrix-call-card'
            style={cardStyle}
        >
            <div style={{fontWeight: 600}}>
                {'📞 '}{title}
            </div>
            <div style={{opacity: 0.72}}>
                {ended ? `Call ended${formatDuration(startAt, endAt) ? ` · ${formatDuration(startAt, endAt)}` : ''}` : 'Call in progress'}
                {participants.length > 0 ? ` · ${participants.join(', ')}` : ''}
            </div>
            {!ended && joinURL && (

                // The URL is validated by safeJoinURL and the link is opened without a referrer.
                // eslint-disable-next-line @mattermost/use-external-link
                <a
                    href={joinURL}
                    target='_blank'
                    rel='noopener noreferrer'
                    style={buttonStyle}
                >
                    {isElementCall ? 'Join the call' : 'Join in Element'}
                </a>
            )}
            {!ended && elementURL && (
                // eslint-disable-next-line @mattermost/use-external-link
                <a
                    href={elementURL}
                    target='_blank'
                    rel='noopener noreferrer'
                >
                    {'I have a Matrix account: open in Element'}
                </a>
            )}
        </div>
    );
};

export default MatrixCallCard;
