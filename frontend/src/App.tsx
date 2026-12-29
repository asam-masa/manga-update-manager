import {useCallback, useEffect, useLayoutEffect, useRef, useState} from 'react';
import type {FormEvent} from 'react';
import {CreateWork, OpenWork, LoadDisplaySettings, SetRegistrationFormVisible, LoadCoverWarnings} from '../wailsjs/go/main/App';
import type {WorkView} from './work-display';
import {WorkList} from './WorkList';
import {apiErrorMessage, isDatabaseStopped} from './work-display';
import {titleMatches} from './work-search';
import {useCoverActions} from './use-cover-actions';
import {CoverProgressNotice} from './CoverProgressNotice';
import type {CoverProgressTarget} from './CoverProgressNotice';
import {EditWorkDialog} from './EditWorkDialog';
import {DeleteWorkDialog} from './DeleteWorkDialog';
import {TagManagementDialog} from './TagManagementDialog';
import {BackupDialog} from './BackupDialog';
import {RestoreDialog} from './RestoreDialog';
import {useBackupSession} from './use-backup-session';
import {useBackupLocations} from './use-backup-locations';
import {TagManagementNotices} from './TagManagementNotices';
import type {TagNotice} from './TagManagementNotices';
import {WorkNotices} from './WorkNotices';
import type {WorkNotice} from './WorkNotices';
import {useWorkListMode} from './use-work-list-mode';
import type {WorkListMode} from './WorkList';
import {useWorkPagination} from './use-work-pagination';
import {WorkPagination} from './WorkPagination';
import {useWorkSort} from './use-work-sort';
import {isWorkSort, sortWorks, workSortOptions} from './work-sort';
import type {WorkSort} from './work-sort';
import {useFutureSchedules} from './use-future-schedules';
import {useJapanToday} from './use-japan-today';
import {scheduledWorks} from './scheduled-works';
import {useLibrarySnapshot} from './use-library-snapshot';
import {validCreatedAt} from './tag-management';
import {useTagSelection} from './use-tag-selection';
import {filterLibrary} from './tag-filter';
import {TagFilterPopup, SelectedTagFilters} from './TagFilter';
import './App.css';

const emptyForm = {url: '', title: '', siteName: '', notes: ''};

function App() {
    const [form, setForm] = useState(emptyForm);
    const library = useLibrarySnapshot();
    const works = library.data?.works ?? null;
    const {loading, error: listError, stopped: listStopped} = library;
    const stoppedRef = useRef(false);
    stoppedRef.current ||= listStopped;
    function stopLibrary() { stoppedRef.current = true; library.stop(); }
    const [saving, setSaving] = useState(false);
    const [saveError, setSaveError] = useState('');
    const [registeredTitle, setRegisteredTitle] = useState<string | null>(null);
    const [formVisible, setFormVisible] = useState(true);
    const [settingsReady, setSettingsReady] = useState(false);
    const [settingsSaving, setSettingsSaving] = useState(false);
    const [settingsWarning, setSettingsWarning] = useState('');
    const [coverWarnings, setCoverWarnings] = useState<{code: string; message: string}[]>([]);
    const [coversReady, setCoversReady] = useState(false);
    const [coverRevision, setCoverRevision] = useState(0);
    const [cleanupPending, setCleanupPending] = useState(false);
    const [editing, setEditing] = useState<WorkView | null>(null);
    const [editStopped, setEditStopped] = useState(false);
    const [editNotices, setEditNotices] = useState<Record<string, {work: WorkView; warnings: string[]}>>({});
    const editOrigin = useRef<HTMLButtonElement | null>(null);
    const searchElement = useRef<HTMLInputElement>(null);
    const opening = useRef(new Set<number>());
    const [accessStates, setAccessStates] = useState<Record<string, {work: WorkView; pending: boolean; error?: string; success?: string}>>({});
    const [deleting, setDeleting] = useState<WorkView | null>(null);
    const [deleteStopped, setDeleteStopped] = useState(false);
    const [deleteNotices, setDeleteNotices] = useState<Record<string, {work: WorkView; missing: boolean; warnings: string[]}>>({});
    const deleteOrigin = useRef<HTMLButtonElement | null>(null);
    const modal = useRef(false);
    const [tagManagementOpen, setTagManagementOpen] = useState(false);
    const [tagManagementStopped, setTagManagementStopped] = useState(false);
    const [tagNotices, setTagNotices] = useState<Record<string, TagNotice>>({});
    const tagManagementButton = useRef<HTMLButtonElement>(null);
    const backup = useBackupSession();
    const backupLocations = useBackupLocations(backup.status?.state === 'finished'
        && backup.result?.executionId === backup.status.executionId ? backup.status.executionId : null);
    const [backupOpen, setBackupOpen] = useState(false);
    const [restoreOpen, setRestoreOpen] = useState(false);
    const restoreButton = useRef<HTMLButtonElement>(null);
    const backupButton = useRef<HTMLButtonElement>(null);
    const backupBusy = backup.selecting || backup.cancelling || backup.reconciling
        || (backup.status !== null && backup.status.state !== 'idle' && backup.status.state !== 'finished');
    // SQLite can reuse IDs. Tombstones identify the deleted registration, not
    // every future work that receives the same numeric ID.
    const removedWorks = useRef(new Set<string>());

    useEffect(() => {
        let active = true;
        // A second frame leaves an initial paint opportunity before cleanup.
        // Backend sync.Once also joins requests after remounts or reloads.
        let frame = requestAnimationFrame(() => {
            frame = requestAnimationFrame(() => {
                setCleanupPending(true);
                void LoadCoverWarnings().then((warnings) => {
                    if (active) { setCoverWarnings(warnings); setCoversReady(true); }
                }).catch(() => {
                    if (active) setCoverWarnings([{code: 'cover_cleanup_unavailable', message: '画像整理の結果を取得できませんでした。アプリを再起動して状態を確認してください。'}]);
                }).finally(() => { if (active) setCleanupPending(false); });
            });
        });
        return () => { active = false; cancelAnimationFrame(frame); };
    }, []);
    const visibleRef = useRef(true);
    const settingsRequest = useRef(0);
    const settingsRevision = useRef(0);
    const settingsQueue = useRef<Promise<void>>(Promise.resolve());
    const displayMode = useWorkListMode(settingsQueue);
    const workSort = useWorkSort(settingsQueue);
    const futureSchedules = useFutureSchedules(settingsQueue);
    const today = useJapanToday();
    const scheduled = workSort.order === 'scheduled_date';
    const scheduleReady = !scheduled || futureSchedules.ready;
    const listPanel = useRef<HTMLElement>(null);
    const [searchInput, setSearchInput] = useState('');
    const [searchQuery, setSearchQuery] = useState('');
    const [candidateQuery, setCandidateQuery] = useState('');
    const [tagFilterOpen, setTagFilterOpen] = useState(false);
    const tagFilterButton = useRef<HTMLButtonElement>(null);
    const tagSelection = useTagSelection(library.data, library.fresh, library.stopped);
    const tagRevision = useRef(tagSelection.selectionRevision);
    const registeredKey = useRef<string | null>(null);
    const navigationRevision = useRef(0);
    if (tagRevision.current !== tagSelection.selectionRevision) {
        tagRevision.current = tagSelection.selectionRevision;
        ++navigationRevision.current; // Also protects navigation after automatic condition removal.
    }
    const pageFocusPending = useRef(false);
    const registrationPage = useRef<{key: string; revision: number} | null>(null);
    const currentPageButton = useRef<HTMLButtonElement>(null);
    const composingSearch = useRef(false);
    const focusAfterToggle = useRef(false);
    const urlInput = useRef<HTMLInputElement>(null);
    const toggleButton = useRef<HTMLButtonElement>(null);
    const submitting = useRef(false);
    const coverActions = useCoverActions(coversReady, () => {
        library.changed();
    }, (id) => modal.current || stoppedRef.current || opening.current.has(id)
        || !!works?.some((work) => work.id === id && removedWorks.current.has(identity(work))), stopLibrary);

    useEffect(() => { setCoverRevision((value) => value + 1); }, [library.data]);

    const loadWorks = useCallback(async (throwOnError = false) => {
        const data = await library.reload();
        if (!data && throwOnError) throw {code: 'storage_error', message: '最新の一覧を取得できません。再読み込みをお試しください。'};
        return data?.works;
    }, [library.reload]);

    useEffect(() => {
        const current = ++settingsRequest.current;
        void (async () => {
            try {
                const value = await LoadDisplaySettings();
                if (current !== settingsRequest.current) return;
                visibleRef.current = value.registrationFormVisible;
                setFormVisible(value.registrationFormVisible);
            } catch (error: unknown) {
                if (current !== settingsRequest.current) return;
                visibleRef.current = true;
                setFormVisible(true);
                setSettingsWarning(apiErrorMessage(error, '表示設定を読み込めませんでした。登録フォームを表示して続行します。'));
            } finally {
                if (current === settingsRequest.current) setSettingsReady(true);
            }
        })();
        return () => { ++settingsRequest.current; };
    }, []);

    useEffect(() => {
        if (!focusAfterToggle.current) return;
        focusAfterToggle.current = false;
        if (formVisible) urlInput.current?.focus();
        else toggleButton.current?.focus();
    }, [formVisible]);

    function toggleForm() {
        if (submitting.current || !settingsReady) return;
        const visible = !visibleRef.current;
        visibleRef.current = visible;
        focusAfterToggle.current = true;
        setFormVisible(visible);
        setSettingsSaving(true);
        const current = settingsRequest.current;
        const revision = ++settingsRevision.current;
        // Serialize explicit actions; never save defaults just because the component mounted.
        settingsQueue.current = settingsQueue.current.then(async () => {
            try {
                await SetRegistrationFormVisible(visible);
                if (current === settingsRequest.current && revision === settingsRevision.current) setSettingsWarning('');
            } catch (error: unknown) {
                if (current === settingsRequest.current && revision === settingsRevision.current) {
                    setSettingsWarning(apiErrorMessage(error, '表示設定を保存できませんでした。再起動すると以前の状態に戻る場合があります。'));
                }
            } finally {
                if (current === settingsRequest.current && revision === settingsRevision.current) setSettingsSaving(false);
            }
        });
    }

    function changeMode(mode: WorkListMode) {
        if (modal.current) return;
        if (displayMode.select(mode)) {
            ++navigationRevision.current;
            listPanel.current?.scrollIntoView?.({block: 'start'});
        }
    }

    function changeSearch(query: string) {
        if (query !== searchQuery) ++navigationRevision.current;
        setSearchQuery(query);
    }

    function changePage(page: number) {
        if (modal.current || !displayMode.ready || !workSort.ready || !scheduleReady || page === pagination.page || page < 1 || page > pagination.total) return;
        ++navigationRevision.current;
        pageFocusPending.current = true;
        pagination.setPage(page);
    }

    function changeSort(order: WorkSort) {
        if (modal.current) return;
        if (workSort.select(order)) {
            ++navigationRevision.current;
            listPanel.current?.scrollIntoView?.({block: 'start'});
        }
    }

    function changeFuture(visible: boolean) {
        if (modal.current) return;
        if (futureSchedules.select(visible)) {
            ++navigationRevision.current;
            listPanel.current?.scrollIntoView?.({block: 'start'});
        }
    }

    function changeTagPopup(open: boolean) {
        if (modal.current) return;
        ++navigationRevision.current;
        setTagFilterOpen(open);
    }
    function changeCandidateQuery(query: string) {
        if (modal.current) return;
        ++navigationRevision.current;
        setCandidateQuery(query);
    }
    function changeTag(id: string, checked: boolean) {
        if (modal.current || !tagSelection.enabled) return;
        ++navigationRevision.current;
        tagSelection.select(id, checked);
    }
    function clearTags() {
        if (modal.current || !tagSelection.enabled) return;
        ++navigationRevision.current;
        tagSelection.clear();
    }

    async function register(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        // Close the gap before React renders the disabled submit button.
        if (stoppedRef.current || modal.current || submitting.current || !settingsReady || !formVisible) return;
        submitting.current = true;
        setSaving(true);
        setSaveError('');
        setRegisteredTitle(null);
        registrationPage.current = null;
        const navigation = navigationRevision.current;
        try {
            const created = await CreateWork({...form, thumbnailPath: ''});
            setForm(emptyForm);
            registeredKey.current = identity(created);
            setRegisteredTitle(created.title);
            // A list failure must not invite a second insert after a successful save.
            const values = await loadWorks();
            // A completed insert must not undo a later navigation or modal action.
            if (values && navigation === navigationRevision.current && !modal.current) {
                registrationPage.current = {key: identity(created), revision: navigation};
            }
        } catch (error: unknown) {
            if (isDatabaseStopped(error)) stopLibrary();
            setSaveError(apiErrorMessage(error, '作品を登録できません。入力内容を確認して再度お試しください。'));
        } finally {
            submitting.current = false;
            setSaving(false);
        }
    }

    async function openWork(id: number) {
        if (stoppedRef.current || modal.current || opening.current.has(id) || coverActions.isPending(id)) return;
        const work = works?.find((value) => value.id === id);
        if (!work || removedWorks.current.has(identity(work))) return;
        const key = identity(work);
        opening.current.add(id);
        setAccessStates((current) => ({...current, [key]: {work, pending: true}}));
        try {
        const updated = await OpenWork(id);
        if (!updated || identity(updated) !== key || !validCreatedAt(updated.lastAccessedAt)) throw new Error('Invalid work open result');
        library.changed();
        setAccessStates((current) => ({...current, [key]: {work, pending: false,
            success: `「${work.title}」のページを開き、最終アクセス日時を保存しました。`}}));
        } catch (cause: unknown) {
            if (isDatabaseStopped(cause)) stopLibrary();
            setAccessStates((current) => ({...current, [key]: {work, pending: false,
                error: apiErrorMessage(cause, '作品を開く処理に失敗しました。再度お試しください。')}}));
        } finally { opening.current.delete(id); }
    }

    function clearResult(kind: 'edit' | 'delete', work: WorkView) {
        // Both maps delete an entry without rewriting any other operation.
        if (kind === 'edit') setEditNotices((current) => {const next = {...current}; delete next[identity(work)]; return next;});
        else setDeleteNotices((current) => {const next = {...current}; delete next[identity(work)]; return next;});
    }
    function dismissNotice(notice: WorkNotice) {
        const key = identity(notice.work);
        if (notice.kind === 'access') setAccessStates((current) => {const next = {...current}; delete next[key]; return next;});
        else if (notice.kind === 'cover') coverActions.dismiss(notice.work);
        else clearResult(notice.kind, notice.work);
        const target = document.getElementById(`work-actions-${key}`);
        if (target instanceof HTMLButtonElement && !target.disabled) target.focus();
        else searchElement.current?.focus();
    }

    function startEdit(work: WorkView, button: HTMLButtonElement) {
        if (stoppedRef.current || removedWorks.current.has(identity(work)) || modal.current || editStopped || deleteStopped || opening.current.has(work.id) || coverActions.isPending(work.id)) return;
        ++navigationRevision.current;
        setTagFilterOpen(false);
        modal.current = true;
        editOrigin.current = button;
        setEditing({...work});
    }
    function openTagManagement() {
        if (modal.current) return;
        ++navigationRevision.current;
        setTagFilterOpen(false);
        modal.current = true; setTagManagementOpen(true);
    }
    function openBackup() {
        if (modal.current) return;
        ++navigationRevision.current; setTagFilterOpen(false);
        modal.current = true; setBackupOpen(true);
    }
    function closeBackup() {
        if (backupBusy) return;
        modal.current = false; setBackupOpen(false);
        requestAnimationFrame(() => {
            const button = backupButton.current;
            if (modal.current || (document.activeElement !== document.body && document.activeElement !== button)) return;
            button?.focus({preventScroll: true});
        });
    }
    function openRestore() {
        if (modal.current) return;
        ++navigationRevision.current; setTagFilterOpen(false);
        modal.current = true; setRestoreOpen(true);
    }
    function closeRestore() {
        modal.current = false; setRestoreOpen(false);
        requestAnimationFrame(() => {
            const button = restoreButton.current;
            if (modal.current || (document.activeElement !== document.body && document.activeElement !== button)) return;
            button?.focus({preventScroll: true});
        });
    }
    useEffect(() => {
        // Reconnect after a renderer reload without starting another backup.
        if (backup.status && backup.status.state !== 'idle' && backup.status.state !== 'finished' && !backupOpen) openBackup();
    }, [backup.status, backupOpen]);
    function closeTagManagement() {
        modal.current = false; setTagManagementOpen(false);
        requestAnimationFrame(() => {
            const button = tagManagementButton.current;
            if (modal.current || (document.activeElement !== document.body && document.activeElement !== button)) return;
            button?.focus({preventScroll: true});
        });
    }
    function closeEdit() {
        modal.current = false;
        setEditing(null);
        requestAnimationFrame(() => {
            const button = editOrigin.current;
            // A notice may have already moved focus to another work or search.
            if (document.activeElement !== document.body && document.activeElement !== button) return;
            if (button?.isConnected && !button.disabled) button.focus();
            else searchElement.current?.focus();
        });
    }
    function edited(work: WorkView, warnings: string[]) {
        library.changed();
        setEditNotices((current) => ({...current, [identity(work)]: {work: {...work}, warnings}}));
    }
    function startDelete(work: WorkView, button: HTMLButtonElement) {
        if (stoppedRef.current || removedWorks.current.has(identity(work)) || modal.current || deleteStopped || editStopped || opening.current.has(work.id) || coverActions.isPending(work.id)) return;
        ++navigationRevision.current;
        setTagFilterOpen(false);
        modal.current = true; deleteOrigin.current = button; setDeleting({...work});
    }
    function closeDelete() {
        modal.current = false; setDeleting(null);
        requestAnimationFrame(() => {
            const button = deleteOrigin.current;
            // Do not steal focus if the user already moved to another control.
            if (document.activeElement !== document.body && document.activeElement !== button) return;
            if (button?.isConnected && !button.disabled) button.focus();
            else searchElement.current?.focus();
        });
    }
    function removed(work: WorkView, missing: boolean, warnings: string[]) {
        removedWorks.current.add(identity(work));
        library.changed();
        setDeleteNotices((current) => ({...current, [identity(work)]: {work: {...work}, missing, warnings}}));
    }

    const filtered = library.data && filterLibrary(library.data.snapshot, {selectedTagIDs: tagSelection.selectedIDs,
        titleQuery: searchQuery, candidateQuery, order: workSort.order, today, showFuture: futureSchedules.visible});
    const matchingIDs = new Set(filtered?.works.map((work) => work.id));
    const matchingWorks = works?.filter((work) => matchingIDs.has(String(work.id)));
    const visibleWorks = matchingWorks ? workSort.order === 'scheduled_date'
        ? scheduledWorks(matchingWorks, today, futureSchedules.visible) : sortWorks(matchingWorks, workSort.order) : undefined;
    // Date changes retain the page; explicit future toggles reset it.
    const pageOrder = scheduled ? `${workSort.order}:${futureSchedules.visible}` : workSort.order;
    const pagination = useWorkPagination(displayMode.mode, JSON.stringify([searchQuery, tagSelection.selectionRevision]), visibleWorks?.length ?? 0, pageOrder);
    const pageWorks = visibleWorks?.slice(pagination.start, pagination.start + pagination.size);
    useLayoutEffect(() => {
        const target = registrationPage.current;
        // Resolve against the committed layout/filter, including a late initial
        // settings restore, rather than the register handler's older snapshot.
        if (target && displayMode.ready && workSort.ready && scheduleReady) {
            registrationPage.current = null;
            if (target.revision === navigationRevision.current && !modal.current && !tagFilterOpen) {
                const index = visibleWorks?.findIndex((work) => identity(work) === target.key) ?? -1;
                if (index >= 0) {
                    const page = Math.floor(index / pagination.size) + 1;
                    pageFocusPending.current = true;
                    if (page !== pagination.page) { pagination.setPage(page); return; }
                }
            }
        }
        if (!pageFocusPending.current) return;
        pageFocusPending.current = false;
        if (modal.current) return;
        listPanel.current?.scrollIntoView?.({block: 'start'});
        currentPageButton.current?.focus({preventScroll: true});
    });
    const progressTargets: CoverProgressTarget[] = Object.values(coverActions.states).flatMap((state) =>
        state.pending && state.operationID && state.kind ? [{operationID: state.operationID, workID: state.work.id, kind: state.kind, title: state.work.title}] : []);
    if (cleanupPending) progressTargets.push({operationID: 'startup-cleanup', workID: 0, kind: 'cleanup'});
    const hiddenByTags = (key: string) => {
        const work = works?.find((value) => identity(value) === key);
        if (!work || !library.fresh || !tagSelection.selectedIDs.length) return false;
        const tags = new Set(library.data?.snapshot.links.filter((link) => link.workID === String(work.id)).map((link) => link.tagID));
        return !tagSelection.selectedIDs.every((id) => tags.has(id));
    };
    const success = registeredTitle === null ? '' : !titleMatches(registeredTitle, searchQuery)
        ? '作品を登録しました。検索条件に一致しないため非表示です。'
        : registeredKey.current && hiddenByTags(registeredKey.current) ? '作品を登録しました。タグ条件に一致しないため非表示です。' : '作品を登録しました。';
    const notices: WorkNotice[] = [
        ...Object.entries(accessStates).map(([key, state]): WorkNotice => ({key: `access:${key}`, work: state.work, kind: 'access', pending: state.pending, error: state.error, success: state.success})),
        ...Object.entries(coverActions.states).filter(([, state]) => state.pending || state.notice).map(([key, state]): WorkNotice =>
            ({key: `cover:${key}`, work: state.work, kind: 'cover', pending: state.pending, ...state.notice})),
        ...Object.entries(editNotices).map(([key, state]): WorkNotice => ({key: `edit:${key}`, work: state.work, kind: 'edit', warnings: state.warnings,
            success: `「${state.work.title}」を保存しました。${!titleMatches(state.work.title, searchQuery) ? '検索条件に一致しないため非表示です。'
                : scheduled && scheduledWorks([state.work], today, futureSchedules.visible).length === 0 ? '未来の予定を非表示にしているため、一覧には表示されません。' : hiddenByTags(identity(state.work)) ? 'タグ条件に一致しないため非表示です。' : ''}`})),
        ...Object.entries(deleteNotices).map(([key, state]): WorkNotice => ({key: `delete:${key}`, work: state.work, kind: 'delete', warnings: state.warnings,
            success: state.missing ? `「${state.work.title}」は既に存在しません。` : `「${state.work.title}」を削除しました。`})),
    ];

    return (
        <main className="app-shell">
            {!backupOpen && backup.result && backup.result.notices.length > 0 &&
                <section className="message error-message" aria-label="バックアップのお知らせ" role="alert">
                    <h2>バックアップのお知らせ</h2><p>{backup.result.message}</p>
                    {backup.result.notices.map((notice, index) => <p key={`${notice.code}-${index}`}>{notice.message}</p>)}
                    <p>バックアップを開くと、直近の結果概要を確認できます。</p>
                </section>}
            {restoreOpen && <RestoreDialog onClose={closeRestore} />}
            {backupOpen && <BackupDialog status={backup.status} result={backup.result} fresh={backup.fresh && !backup.reconciling}
                selecting={backup.selecting} cancelling={backup.cancelling} confirming={backup.reconciling}
                locations={backupLocations} error={backup.commandError || backup.error} onStart={() => {void backup.start();}}
                onCancel={() => {void backup.cancel();}} onReload={backup.reload} onClose={closeBackup} />}
            <TagManagementNotices notices={Object.values(tagNotices)} />
            {tagManagementStopped && <p className="message error-message" role="alert">タグ操作でDB停止または結果不明を検出しました。アプリを再起動して状態を確認してください。</p>}
            {tagManagementOpen && <TagManagementDialog stopped={tagManagementStopped || editStopped || deleteStopped || listStopped}
                notices={Object.values(tagNotices)} onChanged={library.changed} onNotice={(notice) => setTagNotices((old) => ({...old, [notice.id]: notice}))}
                onStopped={() => { stopLibrary(); setTagManagementStopped(true); setEditStopped(true); setDeleteStopped(true); }} onClose={closeTagManagement} />}
            {deleteStopped && <p className="message error-message" role="alert">削除結果またはDBの安全性を確認できないため、追加の編集・削除を停止しています。アプリを再起動して状態を確認してください。</p>}
            {deleting && <DeleteWorkDialog externallyStopped={listStopped} key={identity(deleting)} work={deleting} onReload={async () => (await loadWorks(true))?.find((work) => work.id === deleting.id)}
                onRemoved={removed} onClose={closeDelete} onStopped={() => { stopLibrary(); setDeleteStopped(true); setEditStopped(true); }} onImagesStopped={() => setCoversReady(false)} onStart={(work) => clearResult('delete', work)} />}
            {editStopped && <p className="message error-message" role="alert">編集の保存結果またはDBの安全性を確認できないため、追加の編集を停止しています。アプリを再起動して状態を確認してください。</p>}
            {editing && <EditWorkDialog externallyStopped={listStopped} key={editing.id} work={editing} onSaved={edited} onClose={closeEdit} onStopped={() => { stopLibrary(); setEditStopped(true); }} onStart={(work) => clearResult('edit', work)} />}
            {coverWarnings.length > 0 && <section className="message error-message" role="alert" aria-label="画像整理のお知らせ">
                <h2>画像整理のお知らせ</h2>
                {coverWarnings.map((warning) => <p key={warning.code}>{warning.message}</p>)}
                <button type="button" className="secondary-button" onClick={() => setCoverWarnings([])}>画像整理のお知らせを閉じる</button>
            </section>}
            {!settingsReady && <p role="status">表示設定を読み込んでいます…</p>}
            {settingsSaving && <p role="status">表示設定を保存しています…</p>}
            {settingsWarning && <p className="message error-message" role="alert">{settingsWarning}</p>}
            <div className={`workspace${settingsReady && formVisible ? '' : ' registration-hidden'}`}>
                <section id="registration-panel" className="registration-panel" hidden={!settingsReady || !formVisible} aria-labelledby="registration-heading">
                    <h2 id="registration-heading">作品を登録</h2>
                    <p className="section-description">URLとタイトルは必須です。</p>
                    <form onSubmit={register} aria-busy={saving} onKeyDown={(event) => {
                        if (event.key === 'Enter' && (event.nativeEvent.isComposing || event.keyCode === 229)) event.preventDefault();
                    }}>
                        <fieldset disabled={saving}>
                            <label htmlFor="work-url">作品URL <span className="required">必須</span></label>
                            <input ref={urlInput} id="work-url" type="url" required value={form.url}
                                placeholder="https://example.com/manga/1"
                                onChange={(event) => setForm({...form, url: event.target.value})} />
                            <label htmlFor="work-title">タイトル <span className="required">必須</span></label>
                            <input id="work-title" required value={form.title}
                                onChange={(event) => setForm({...form, title: event.target.value})} />
                            <label htmlFor="work-site">サイト名 <span className="optional">任意</span></label>
                            <input id="work-site" value={form.siteName}
                                onChange={(event) => setForm({...form, siteName: event.target.value})} />
                            <label htmlFor="work-notes">メモ <span className="optional">任意</span></label>
                            <textarea id="work-notes" rows={4} value={form.notes}
                                onChange={(event) => setForm({...form, notes: event.target.value})} />
                            <button className="primary-button" type="submit">{saving ? '登録中…' : '登録する'}</button>
                        </fieldset>
                        {saveError && <p className="message error-message" role="alert">{saveError}</p>}
                        <p className="success-message" role="status">{success}</p>
                    </form>
                </section>
                <section ref={listPanel} className="list-panel" aria-labelledby="list-heading">
                    <div className="list-heading">
                        <h2 id="list-heading" className="visually-hidden">登録した作品</h2>
                        <span className="work-count" title={works === null ? '一覧を読み込み中' : `${visibleWorks?.length}件 / 全${works.length}件`}>{works === null ? '…' : `${visibleWorks?.length}件 / 全${works.length}件`}</span>
                        <div className="mode-switch" role="group" aria-label="一覧の表示形式">
                            {([['compact', '小型', '小型表示'], ['rows', '行一覧', '行一覧'], ['cards', 'カード', 'メモなしカード']] as const).map(([mode, label, name]) =>
                                <button key={mode} type="button" className="secondary-button" aria-label={name} aria-pressed={displayMode.mode === mode}
                                    disabled={!displayMode.ready} onClick={() => changeMode(mode)}>{label}</button>)}
                        </div>
                        <button ref={toggleButton} type="button" className="secondary-button registration-toggle" disabled={saving || !settingsReady || listStopped}
                            aria-label={!settingsReady ? '表示設定を読み込み中…' : formVisible ? '登録フォームを閉じる' : '作品を登録'}
                            aria-expanded={settingsReady && formVisible} aria-controls="registration-panel" onClick={toggleForm}>
                            {!settingsReady ? '登録…' : formVisible ? '閉じる' : '登録'}
                        </button>
                        <button type="button" className="secondary-button reload-button" aria-label="再読み込み" title="再読み込み" disabled={loading || saving || listStopped}
                            onClick={() => { void loadWorks(); }}>↻</button>
                    </div>
                    <div className="search-controls">
                        <button ref={tagManagementButton} type="button" className="secondary-button" aria-haspopup="dialog" onClick={openTagManagement}>タグ管理</button>
                        <button ref={backupButton} type="button" className="secondary-button" aria-haspopup="dialog" onClick={openBackup}>バックアップ</button>
                        <button ref={restoreButton} type="button" className="secondary-button" aria-haspopup="dialog" onClick={openRestore}>復元</button>
                        <label htmlFor="title-search" className="visually-hidden">漫画名で検索</label>
                        <input ref={searchElement} id="title-search" type="search" placeholder="漫画名で検索" value={searchInput}
                            onCompositionStart={() => { composingSearch.current = true; }}
                            onCompositionEnd={(event) => {
                                composingSearch.current = false;
                                setSearchInput(event.currentTarget.value);
                                changeSearch(event.currentTarget.value);
                            }}
                            onChange={(event) => {
                                setSearchInput(event.target.value);
                                if (!composingSearch.current) changeSearch(event.target.value);
                            }} />
                        <label htmlFor="work-sort" className="visually-hidden">並び順</label>
                        <select id="work-sort" value={workSort.order} disabled={!workSort.ready} onChange={(event) => {
                            if (isWorkSort(event.target.value)) changeSort(event.target.value);
                        }}>{workSortOptions.map(([order, label]) => <option key={order} value={order}>{label}</option>)}</select>
                        <TagFilterPopup open={tagFilterOpen} setOpen={changeTagPopup} available={library.data !== null}
                            enabled={tagSelection.enabled} candidates={filtered?.candidates ?? []} totalTags={library.data?.snapshot.tags.length ?? 0}
                            selectedIDs={tagSelection.selectedIDs} trigger={tagFilterButton} onQuery={changeCandidateQuery} onSelect={changeTag} />
                        {scheduled && <label className="future-schedules"><input type="checkbox" checked={futureSchedules.visible} disabled={!futureSchedules.ready}
                            onChange={(event) => changeFuture(event.target.checked)} />未来の予定を表示</label>}
                    </div>
                    <SelectedTagFilters tags={tagSelection.selectedTags} enabled={tagSelection.enabled} trigger={tagFilterButton}
                        onRemove={(id) => changeTag(id, false)} onClear={clearTags} />
                    {tagSelection.notice && <section key={tagSelection.notice.id} className="message cover-result" aria-label="タグ条件の変更">
                        <p role="status">{tagSelection.notice.message}</p>
                        <button type="button" className="secondary-button" onClick={() => {tagSelection.dismissNotice(); tagFilterButton.current?.focus();}}>条件変更のお知らせを閉じる</button>
                    </section>}
                    {!displayMode.ready && <p role="status">表示形式を読み込んでいます…</p>}
                    {displayMode.saving && <p role="status">表示形式を保存しています…</p>}
                    {displayMode.warning && <p className="message error-message" role="alert">{displayMode.warning}</p>}
                    {!workSort.ready && <p role="status">並び順を読み込んでいます…</p>}
                    {workSort.saving && <p role="status">並び順を保存しています…</p>}
                    {workSort.warning && <p className="message error-message" role="alert">{workSort.warning}</p>}
                    {scheduled && !futureSchedules.ready && <p role="status">未来の予定の表示設定を読み込んでいます…</p>}
                    {futureSchedules.saving && <p role="status">未来の予定の表示設定を保存しています…</p>}
                    {futureSchedules.warning && <p className="message error-message" role="alert">{futureSchedules.warning}</p>}
                    <WorkPagination {...pagination} count={visibleWorks?.length ?? 0} position="top" disabled={!displayMode.ready || !workSort.ready || !scheduleReady}
                        onChange={changePage} currentRef={currentPageButton} />
                    <CoverProgressNotice targets={progressTargets} works={works} />
                    <WorkNotices notices={notices} onDismiss={dismissNotice} />
                    {loading && <p className="loading-message" role="status">一覧を読み込んでいます…</p>}
                    {works !== null && !library.fresh && <p className="message" role="status">最新情報は未確認です。前回取得した一覧を表示しています。</p>}
                    {listError && <div className="message error-message" role="alert">
                        <p>{listError}</p>
                        {!listStopped && <p>一覧を再読み込みしてください。登録した作品は再登録する必要はありません。</p>}
                    </div>}
                    <div aria-busy={loading}>
                        {works !== null && visibleWorks !== undefined && <>
                            {works.length > 0 && visibleWorks.length === 0 && !loading && !listError &&
                                <div className="empty-state" role="status">
                                    <h3>{tagSelection.selectedIDs.length || (scheduled && !futureSchedules.visible) ? '表示条件に一致する作品がありません' : '検索条件に一致する作品がありません'}</h3>
                                    <p>{tagSelection.selectedIDs.length ? 'タグ条件を減らすか、検索文字・予定条件を変更してください。'
                                        : scheduled && !futureSchedules.visible ? '検索文字を変更するか、未来の予定を表示してください。' : '検索文字を変更するか、空欄にして全作品を表示してください。'}</p>
                                    {tagSelection.selectedIDs.length > 0 && <button type="button" className="secondary-button" disabled={!tagSelection.enabled}
                                        onClick={clearTags}>タグ条件をすべて解除</button>}
                                </div>}
                            <WorkList orderKey={scheduled ? `${pageOrder}:${today}` : workSort.order} mode={displayMode.mode} works={pageWorks ?? []} showEmpty={works.length === 0 && !loading && !listError} onOpen={openWork} isOpening={(work) => listStopped || removedWorks.current.has(identity(work)) || (accessStates[identity(work)]?.pending ?? false)}
                                scheduleSort={{active: scheduled, disabled: !workSort.ready, select: () => changeSort('scheduled_date')}}
                                coversReady={coversReady} coverRevision={coverRevision} coverActions={coverActions} editing={{onEdit: startEdit, stopped: editStopped || deleteStopped}}
                                deleting={{onDelete: startDelete, stopped: editStopped || deleteStopped}} />
                            <WorkPagination {...pagination} count={visibleWorks.length} position="bottom" disabled={!displayMode.ready || !workSort.ready || !scheduleReady} onChange={changePage} />
                        </>}
                    </div>
                </section>
            </div>
        </main>
    );
}

export default App;

function identity(work: WorkView): string { return JSON.stringify([work.id, work.createdAt]); }
