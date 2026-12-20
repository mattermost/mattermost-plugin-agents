// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {BaseWebSocketMessage} from '@mattermost/client';

import type {ConversationResponse} from '@/types/conversation';

// The client's WebSocketMessage union only covers core server events, so plugin
// events are described with the open-ended base shape instead.
export type PluginWebSocketMessage<T> = BaseWebSocketMessage<string, T>;

export interface Skill {
    id: string;
    creator_id: string;
    name: string;
    description: string;
    template: string;
    is_shared: boolean;
    created_at: number;
    updated_at: number;
    deleted_at: number;
}

export interface Routine {
    id: string;
    title: string;
    prompt: string;
    agent_id: string;
    owner_user_id: string;
    days_of_week: number;
    time_of_day: string;
    timezone: string;
    is_recurring: boolean;
    recurrence: string;
    recurrence_interval: number;
    month_week: number;
    month_day: number;
    month: number;
    enabled: boolean;
    delivery_mode: string;
    delivery_user_id: string;
    delivery_channel_id?: string;
    delivery_root_post_id?: string;
    acting_user_id?: string;
    skill_ids: string[];
    next_run_at: number;
    last_run_at: number;
    run_count: number;
    last_status: string;
    last_skip_reason?: string;
    last_conversation_id?: string;
    last_post_id?: string;
    create_at: number;
    update_at: number;
    delete_at: number;
}

export type RoutineInput = {
    title: string;
    prompt: string;
    days_of_week: number;
    time_of_day: string;
    timezone: string;
    is_recurring: boolean;
    recurrence: string;
    recurrence_interval: number;
    month_week: number;
    month_day: number;
    month: number;
    enabled?: boolean;
    delivery_mode: string;
    delivery_user_id: string;
    acting_user_id?: string;
    skill_ids: string[];
    updated_at?: number;
};

export interface RoutineRun {
    id: string;
    routine_id: string;
    agent_id: string;
    scheduled_for: number;
    started_at: number;
    finished_at: number;
    status: string;
    skip_reason?: string;
    conversation_id?: string;
    post_id?: string;
    create_at: number;
}

/** One fire attempt plus its agent conversation log (null when none was recorded). */
export interface RoutineRunLog {
    run: RoutineRun;
    conversation: ConversationResponse | null;
}
