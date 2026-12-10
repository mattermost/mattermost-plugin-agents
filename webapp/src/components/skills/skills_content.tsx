// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useState, useEffect, useCallback, useMemo} from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector, useDispatch} from 'react-redux';

import {PinOutlineIcon, PinIcon, PlusIcon} from '@mattermost/compass-icons/components';

import {Button} from '@mattermost/compass-ui/components/button';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {IconButton} from '@mattermost/compass-ui/components/icon-button';
import {SearchInput} from '@mattermost/compass-ui/components/search-input';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Tabs} from '@mattermost/compass-ui/components/tabs';

import {getSkills, getPinnedSkillIds} from '@/selectors';
import {fetchSkills, fetchPinnedSkillIds} from '@/redux';
import {createSkill, updateSkill, deleteSkill, setSkillPin} from '@/client';

import ConfirmationDialog from '../confirmation_dialog';
import {TooltipAboveModals} from '@/components/dropdown';
import {UnderlineTab, UnderlineTabs} from '@/components/underline_tabs';

import SkillForm from './skill_form';

const SheetContent = styled.div`
    display: flex;
    flex-direction: column;
    height: 100%;
`;

const ModalBody = styled.div<{$stickyFormFooter?: boolean}>`
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
    overflow-y: ${({$stickyFormFooter}) => ($stickyFormFooter ? 'hidden' : 'auto')};
`;

const TabBar = styled(UnderlineTabs)`
    padding: 0 var(--spacing-xxxl);
`;

// Page layout mirrors the All agents list: the host column owns the horizontal
// padding, tabs sit above a full-width search, and the list has no side margins.
const PageTabs = styled(Tabs)`
    margin-bottom: var(--spacing-l);
    flex-shrink: 0;
`;

const PageSearchRow = styled.div`
    padding: 0 0 var(--spacing-l);
    flex-shrink: 0;
`;

const PageSkillEmptyState = styled(EmptyState)`
    padding-top: var(--spacing-xxl);
`;

const ToolbarRow = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-m);
    padding: var(--spacing-l) var(--spacing-xxxl);
`;

const SearchContainer = styled.div`
    flex: 1;
    min-width: 0;

    /* SearchInput draws its own focus ring; suppress the host a11y ring on the inner input. */
    input.a11y--focused {
        box-shadow: none !important;
        outline: none !important;
    }
`;

const SkillList = styled.div<{$page?: boolean}>`
    display: flex;
    flex-direction: column;
    margin: ${({$page}) => ($page ? '0' : '0 var(--spacing-xxxl) var(--spacing-l)')};
    border-top: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
`;

const SkillRowContainer = styled.div`
    border-bottom: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
    background: var(--center-channel-bg);

    &:hover {
        background: rgba(var(--center-channel-color-rgb), 0.04);
    }
`;

const SkillRowHeader = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-xs);
    padding-right: var(--spacing-l);
`;

const SkillRowMain = styled.div`
    flex: 1;
    min-width: 0;
    padding: var(--spacing-l) 0 var(--spacing-l) var(--spacing-l);
    cursor: pointer;

    &:focus-visible {
        outline: none;
        box-shadow: inset 0 0 0 2px var(--button-bg);
    }
`;

const SkillInfo = styled.div`
    flex: 1;
    min-width: 0;
`;

const SkillName = styled.div`
    font-size: var(--font-size-100);
    font-weight: var(--font-weight-semibold);
    line-height: var(--line-height-100);
    color: var(--center-channel-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
`;

const SkillDescription = styled.div`
    font-size: var(--font-size-75);
    line-height: var(--line-height-75);
    color: rgba(var(--center-channel-color-rgb), 0.56);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
`;

const PinButton = styled(IconButton)`
    flex-shrink: 0;
`;

const ErrorBanner = styled(SectionNotice)<{$page?: boolean}>`
    flex-shrink: 0;
    margin: ${({$page}) => ($page ? '0 0 var(--spacing-xs)' : 'var(--spacing-xs) var(--spacing-xxxl) 0')};
`;

export interface SkillsContentRenderProps {

    /** Header title for the current view: list, "New Skill", or the skill being edited. */
    title: React.ReactNode;

    /** True while the create or edit form is showing, i.e. a back affordance applies. */
    showBack: boolean;

    /** Returns from the create/edit form to the list. */
    onBack: () => void;

    /**
     * Page layout only, list view only: the "Create new" action, for the host to
     * place in its header. Null in the modal layout and while a form is showing.
     */
    createAction: React.ReactNode;

    /** The view itself; the host places it under its own chrome. */
    body: React.ReactNode;
}

interface SkillsContentProps {

    /**
     * Whether the host is currently showing the content. Turning true clears the
     * error banner and (re)fetches skills and pins; turning false resets
     * the view back to the list.
     */
    active: boolean;

    /**
     * 'modal' (default) keeps the modal's inset tabs/toolbar. 'page' drops the
     * inset padding (the host column provides it), uses compass Tabs, and hands
     * the Create action to the host via `createAction`.
     */
    layout?: 'modal' | 'page';

    /** Presentation contract: the host renders its own title/back chrome around `body`. */
    children: (props: SkillsContentRenderProps) => React.ReactNode;
}

// The delete confirmation sits above the host product header on the page, and above the modal (2000)
// in the modal.
const CONFIRM_Z_INDEX = {page: 1100, modal: 3000};

const SkillsContent = ({active, layout = 'modal', children}: SkillsContentProps) => {
    const isPage = layout === 'page';
    const intl = useIntl();
    const dispatch = useDispatch();
    const skills = useSelector(getSkills);
    const pinnedIds = useSelector(getPinnedSkillIds);
    const currentUserId = useSelector((state: any) => state.entities.users.currentUserId);

    const [activeTab, setActiveTab] = useState<'all' | 'yours'>('all');
    const [searchQuery, setSearchQuery] = useState('');
    const [editingSkillId, setEditingSkillId] = useState<string | null>(null);
    const [showCreateForm, setShowCreateForm] = useState(false);
    const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null);
    const [error, setError] = useState('');

    const editingSkill = useMemo(() => {
        if (!editingSkillId || !skills?.length) {
            return null;
        }
        return skills.find((s) => s.id === editingSkillId) ?? null;
    }, [editingSkillId, skills]);

    useEffect(() => {
        if (editingSkillId && skills && !skills.some((s) => s.id === editingSkillId)) {
            setEditingSkillId(null);
        }
    }, [editingSkillId, skills]);

    useEffect(() => {
        if (active) {
            setError('');
            dispatch(fetchSkills() as any);
            dispatch(fetchPinnedSkillIds() as any);
            return;
        }
        setShowCreateForm(false);
        setEditingSkillId(null);
        setSearchQuery('');
        setDeleteConfirmId(null);
    }, [active, dispatch]);

    const handleTogglePin = useCallback(async (skillId: string) => {
        const isPinned = pinnedIds.includes(skillId);
        try {
            await setSkillPin(skillId, !isPinned);
            dispatch(fetchPinnedSkillIds() as any);
        } catch (e) {
            console.error('Failed to toggle pin:', e); // eslint-disable-line no-console
            setError(intl.formatMessage({defaultMessage: 'Failed to update pin. Please try again.'}));
        }
    }, [pinnedIds, dispatch, intl]);

    const handleCreate = useCallback(async (data: {name: string; description: string; template: string; is_shared: boolean}) => {
        try {
            await createSkill(data);
            dispatch(fetchSkills() as any);
            setShowCreateForm(false);
        } catch (e) {
            console.error('Failed to create skill:', e); // eslint-disable-line no-console
            setError(intl.formatMessage({defaultMessage: 'Failed to create skill. Please try again.'}));
        }
    }, [dispatch, intl]);

    const handleUpdate = useCallback(async (id: string, data: {name: string; description: string; template: string; is_shared: boolean}) => {
        try {
            await updateSkill(id, data);
            dispatch(fetchSkills() as any);
            setEditingSkillId(null);
        } catch (e) {
            console.error('Failed to update skill:', e); // eslint-disable-line no-console
            setError(intl.formatMessage({defaultMessage: 'Failed to update skill. Please try again.'}));
        }
    }, [dispatch, intl]);

    const handleDelete = useCallback(async (id: string) => {
        try {
            await deleteSkill(id);
            dispatch(fetchSkills() as any);
            dispatch(fetchPinnedSkillIds() as any);
            setEditingSkillId(null);
            setDeleteConfirmId(null);
        } catch (e) {
            console.error('Failed to delete skill:', e); // eslint-disable-line no-console
            setError(intl.formatMessage({defaultMessage: 'Failed to delete skill. Please try again.'}));
            setDeleteConfirmId(null);
        }
    }, [dispatch, intl]);

    const handleFormBack = useCallback(() => {
        setShowCreateForm(false);
        setEditingSkillId(null);
    }, []);

    const filteredSkills = (skills || []).filter((skill) => {
        if (activeTab === 'yours' && skill.creator_id !== currentUserId) {
            return false;
        }
        if (searchQuery) {
            const q = searchQuery.toLowerCase();
            return skill.name.toLowerCase().includes(q) || skill.description.toLowerCase().includes(q);
        }
        return true;
    });

    const openCreateForm = () => {
        setShowCreateForm(true);
        setEditingSkillId(null);
    };

    const createButton = (
        <Button
            emphasis={isPage ? 'primary' : 'tertiary'}
            leadingIcon={<Icon glyph={<PlusIcon/>}/>}
            onClick={openCreateForm}
        >
            <FormattedMessage defaultMessage='Create new'/>
        </Button>
    );

    const searchInput = (
        <SearchContainer>
            <SearchInput
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                onClear={() => setSearchQuery('')}
                clearLabel={intl.formatMessage({defaultMessage: 'Clear search'})}
                placeholder={intl.formatMessage({defaultMessage: 'Search skills'})}
                aria-label={intl.formatMessage({defaultMessage: 'Search skills'})}
            />
        </SearchContainer>
    );

    const title = (() => {
        if (showCreateForm) {
            return <FormattedMessage defaultMessage='New Skill'/>;
        }
        if (editingSkill) {
            return editingSkill.name;
        }
        return <FormattedMessage defaultMessage='Skills'/>;
    })();

    const body = (
        <SheetContent>
            {showCreateForm || editingSkill ? (
                <ModalBody
                    $stickyFormFooter={Boolean(
                        showCreateForm ||
                (editingSkill && editingSkill.creator_id === currentUserId),
                    )}
                >
                    {error && (
                        <ErrorBanner
                            $page={isPage}
                            type='danger'
                            title={error}
                        />
                    )}
                    {showCreateForm ? (
                        <SkillForm
                            flush={isPage}
                            stickyFooter={true}
                            onSave={handleCreate}
                            onDiscard={handleFormBack}
                        />
                    ) : (
                        editingSkill && (
                            <SkillForm
                                flush={isPage}
                                stickyFooter={editingSkill.creator_id === currentUserId}
                                skill={editingSkill}
                                readOnly={editingSkill.creator_id !== currentUserId}
                                onSave={(data) => handleUpdate(editingSkill.id, data)}
                                onDiscard={handleFormBack}
                                {...(editingSkill.creator_id === currentUserId ? {onDelete: () => setDeleteConfirmId(editingSkill.id)} : {})}
                            />
                        )
                    )}
                </ModalBody>
            ) : (
                <>
                    {isPage ? (
                        <>
                            <PageTabs
                                tabs={[
                                    {key: 'all', label: <FormattedMessage defaultMessage='All Skills'/>},
                                    {key: 'yours', label: <FormattedMessage defaultMessage='Your Skills'/>},
                                ]}
                                activeKey={activeTab}
                                onChange={(key) => setActiveTab(key as 'all' | 'yours')}
                            />
                            <PageSearchRow>{searchInput}</PageSearchRow>
                        </>
                    ) : (
                        <>
                            <TabBar role='tablist'>
                                <UnderlineTab
                                    type='button'
                                    role='tab'
                                    $active={activeTab === 'all'}
                                    aria-selected={activeTab === 'all'}
                                    tabIndex={activeTab === 'all' ? 0 : -1}
                                    onClick={() => setActiveTab('all')}
                                >
                                    <FormattedMessage defaultMessage='All Skills'/>
                                </UnderlineTab>
                                <UnderlineTab
                                    type='button'
                                    role='tab'
                                    $active={activeTab === 'yours'}
                                    aria-selected={activeTab === 'yours'}
                                    tabIndex={activeTab === 'yours' ? 0 : -1}
                                    onClick={() => setActiveTab('yours')}
                                >
                                    <FormattedMessage defaultMessage='Your Skills'/>
                                </UnderlineTab>
                            </TabBar>
                            <ToolbarRow>
                                {searchInput}
                                {createButton}
                            </ToolbarRow>
                        </>
                    )}
                    <ModalBody>
                        {error && (
                            <ErrorBanner
                                $page={isPage}
                                type='danger'
                                title={error}
                            />
                        )}
                        <SkillList $page={isPage}>
                            {filteredSkills.map((skill) => {
                                const isPinned = pinnedIds.includes(skill.id);
                                let pinLabel = intl.formatMessage({defaultMessage: 'Pin skill'});
                                if (isPinned) {
                                    pinLabel = intl.formatMessage({defaultMessage: 'Unpin skill'});
                                }
                                const openSkill = () => {
                                    setEditingSkillId(skill.id);
                                    setShowCreateForm(false);
                                };

                                return (
                                    <SkillRowContainer key={skill.id}>
                                        <SkillRowHeader>
                                            <SkillRowMain
                                                role='button'
                                                tabIndex={0}
                                                aria-label={intl.formatMessage(
                                                    {defaultMessage: 'Open skill {name}'},
                                                    {name: skill.name},
                                                )}
                                                onClick={openSkill}
                                                onKeyDown={(e) => {
                                                    if (e.key === 'Enter' || e.key === ' ') {
                                                        e.preventDefault();
                                                        openSkill();
                                                    }
                                                }}
                                            >
                                                <SkillInfo>
                                                    <SkillName>{skill.name}</SkillName>
                                                    {skill.description && (
                                                        <SkillDescription>{skill.description}</SkillDescription>
                                                    )}
                                                </SkillInfo>
                                            </SkillRowMain>
                                            <TooltipAboveModals title={pinLabel}>
                                                <PinButton
                                                    size='small'
                                                    active={isPinned}
                                                    aria-pressed={isPinned}
                                                    icon={<Icon glyph={isPinned ? <PinIcon/> : <PinOutlineIcon/>}/>}
                                                    onClick={() => handleTogglePin(skill.id)}
                                                    aria-label={pinLabel}
                                                />
                                            </TooltipAboveModals>
                                        </SkillRowHeader>
                                    </SkillRowContainer>
                                );
                            })}
                            {filteredSkills.length === 0 && (
                                isPage ? (
                                    <PageSkillEmptyState title={<FormattedMessage defaultMessage='No skills found'/>}/>
                                ) : (
                                    <EmptyState title={<FormattedMessage defaultMessage='No skills found'/>}/>
                                )
                            )}
                        </SkillList>
                    </ModalBody>
                </>
            )}
        </SheetContent>
    );

    return (
        <>
            {children({
                title,
                showBack: Boolean(showCreateForm || editingSkill),
                onBack: handleFormBack,
                createAction: isPage && !showCreateForm && !editingSkill ? createButton : null,
                body,
            })}
            <ConfirmationDialog
                show={deleteConfirmId !== null}
                title={<FormattedMessage defaultMessage='Delete skill'/>}
                message={<FormattedMessage defaultMessage='Are you sure you want to delete this skill? This action cannot be undone.'/>}
                confirmButtonText={<FormattedMessage defaultMessage='Delete'/>}
                onConfirm={() => deleteConfirmId && handleDelete(deleteConfirmId)}
                onCancel={() => setDeleteConfirmId(null)}
                isDestructive={true}
                managedAccessibility={true}
                zIndex={CONFIRM_Z_INDEX[layout]}
            />
        </>
    );
};

export default SkillsContent;
