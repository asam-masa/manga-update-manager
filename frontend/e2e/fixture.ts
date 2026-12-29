import {test as base, expect} from '@playwright/test';
import type {LibrarySnapshot} from '../src/library-snapshot';

const instant = '2026-11-02T09:00:00+09:00';
const snapshot: LibrarySnapshot = {
    works: [1, 2].map((id) => ({
        id: String(id), url: `https://example.invalid/manga/${id}`, title: `ブラウザー確認${id}`,
        siteName: '合成サイト', thumbnailPath: id === 1 ? 'covers/synthetic.png' : '', notes: '',
        createdAt: instant, updatedAt: instant, lastAccessedAt: null, scheduledDate: null,
    })),
    tags: [{id: '1', name: '合成タグ'}], links: [{workID: '1', tagID: '1'}],
};
const visualSnapshot: LibrarySnapshot = {
    works: Array.from({length: 6}, (_, index) => ({
        ...snapshot.works[0], id: String(index + 1),
        title: index === 0 ? '長いタイトルの架空作品・異世界の図書館で見つけた物語と仲間たちの冒険'.repeat(3) : `表示確認の架空作品${index + 1}`,
        url: `https://example.invalid/manga/${index + 1}/${'long-path-'.repeat(index === 0 ? 18 : 0)}`,
        thumbnailPath: index === 0 || index === 2 ? `covers/synthetic-${index}.png` : '',
        siteName: index === 1 ? '' : '合成サイト',
        lastAccessedAt: index % 2 === 0 ? instant : null,
        scheduledDate: index % 2 === 0 ? '2026-11-02' : null,
    })), tags: snapshot.tags, links: snapshot.links,
};
const operationSnapshot: LibrarySnapshot = {
    works: Array.from({length: 45}, (_, index) => ({
        ...snapshot.works[0], id: String(index + 1),
        title: index === 0 ? 'マンガ物語' : `作品${index + 1}`,
        url: `https://example.invalid/manga/${index + 1}`, thumbnailPath: '',
    })),
    tags: ['マンガ', '連載中', '未使用', 'シリーズ2', 'シリーズ10'].map((name, i) => ({id: String(i + 1), name})),
    links: Array.from({length: 45}, (_, index) => [
        ...(index < 23 ? [{workID: String(index + 1), tagID: '1'}] : []),
        ...(index < 16 || (index >= 23 && index < 30) ? [{workID: String(index + 1), tagID: '2'}] : []),
    ]).flat(),
};
// Authored here, not downloaded. Never placed under src/ or public/.
const cover = '<svg xmlns="http://www.w3.org/2000/svg" width="160" height="220"><rect width="160" height="220" fill="#4e8b75"/><circle cx="80" cy="90" r="45" fill="#c9e6cb"/></svg>';

export const test = base.extend<{scenario: 'smoke' | 'visual' | 'operations'}>({
    scenario: ['smoke', {option: true}],
    page: async ({page, context, baseURL, scenario}, use) => {
        const problems: string[] = [];
        page.on('pageerror', (error) => problems.push(error.message));
        await context.route('**/*', async (route) => {
            const url = new URL(route.request().url());
            if (url.origin !== baseURL) {
                problems.push(`Blocked external request: ${url.origin}`);
                await route.abort('blockedbyclient');
            } else if (url.pathname === '/__covers/works/1') {
                await route.fulfill({contentType: 'image/svg+xml', body: cover});
            } else if (scenario === 'visual' && url.pathname === '/__covers/works/3') {
                await route.fulfill({status: 404, body: ''});
            } else if (url.pathname.startsWith('/__covers/')) {
                problems.push(`Unexpected cover request: ${url.pathname}`);
                await route.abort('blockedbyclient');
            } else {
                await route.continue();
            }
        });
        await page.clock.setFixedTime(new Date(instant));
        await page.addInitScript((initial) => {
            const data = structuredClone(initial);
            let formVisible = false;
            let mode = 'cards';
            let order = 'registration_asc';
            const calls: string[] = [];
            const backup = JSON.parse(sessionStorage.getItem('synthetic-backup') ?? 'null') ?? {
                state: 'idle', hold: false, selectionCancelled: false, unknown: false,
            };
            const saveBackup = () => sessionStorage.setItem('synthetic-backup', JSON.stringify(backup));
            (window as unknown as {__backupTest: typeof backup}).__backupTest = backup;
            const restore: {selection: string; status: string; hold: boolean; id: string} = {
                selection: 'ok', status: 'completed', hold: false, id: '',
            };
            (window as unknown as {__restoreTest: typeof restore}).__restoreTest = restore;
            const currentTag = (expected: {id: string; name: string}) => {
                const tag = data.tags.find((tag) => tag.id === expected.id);
                if (!tag || tag.name !== expected.name) throw new Error('Synthetic tag confirmation mismatch');
                return tag;
            };
            const preview = (id: string) => ({
                tag: data.tags.find((tag) => tag.id === id),
                works: data.works.filter((work) => data.links.some((link) => link.workID === work.id && link.tagID === id))
                    .map(({id, createdAt, title}) => ({id, createdAt, title})),
            });
            const api: Record<string, (...args: unknown[]) => Promise<unknown>> = {
                GetBackupStatus: async () => ({executionId: backup.state === 'idle' ? '' : '1', state: backup.state,
                    stage: backup.state === 'idle' ? 'unobserved' : backup.state === 'running' ? 'database' : 'cleanup',
                    elapsedSeconds: backup.state === 'idle' ? 0 : 12, canCancel: backup.state === 'running',
                    result: backup.state !== 'finished' ? null : {publication: backup.unknown ? 'unknown' : 'confirmed',
                        hasWarnings: true, omittedImageCount: backup.imageTotal ?? 1, workNamesState: 'available', workCount: backup.workTotal ?? 1}}),
                GetBackupOmittedImages: async (id, value) => {
                    if (id !== '1' || backup.state !== 'finished' || backup.detailsFailed) throw new Error('Synthetic details unavailable');
                    const page = Number(value), total = backup.imageTotal ?? 1;
                    return {executionId: id, page, pageSize: 50, pages: Math.max(1, Math.ceil(total / 50)), total,
                        items: Array.from({length: Math.min(50, total - (page - 1) * 50)}, (_, i) => ({
                            imageId: ((page - 1) * 50 + i + 1).toString(16).padStart(32, '0'), reason: 'missing'}))};
                },
                GetBackupOmittedImageWorks: async (id, imageId, value) => {
                    if (id !== '1' || backup.state !== 'finished' || backup.detailsFailed) throw new Error('Synthetic details unavailable');
                    const page = Number(value), total = backup.workTotal ?? 1;
                    return {executionId: id, imageId, page, pageSize: 50, pages: Math.max(1, Math.ceil(total / 50)), total,
                        items: Array.from({length: Math.min(50, total - (page - 1) * 50)}, (_, i) => ({
                            workId: String((page - 1) * 50 + i + 1), title: `対象作品${(page - 1) * 50 + i + 1}・${'長い作品名'.repeat(8)}`}))};
                },
                GetBackupResult: async (id) => {
                    if (id !== '1' || backup.state !== 'finished') throw new Error('Synthetic result not retained');
                    return {executionId: '1', outcome: backup.unknown ? 'unknown' : 'saved_with_warnings',
                        message: backup.unknown ? '保存の成否を確認できません。' : 'バックアップは保存されています。',
                        cancellationObserved: false, retryAllowed: !backup.unknown,
                        notices: [{code: 'images_omitted', message: '一部の画像を除外しています。'}]};
                },
                GetBackupLocations: async (id) => {
                    if (id !== '1' || backup.state !== 'finished' || backup.locationsFailed) throw new Error('Synthetic locations unavailable');
                    const path = 'H:\\合成バックアップ\\' + '長いフォルダー'.repeat(15) + '\\saved.zip';
                    return {executionId: '1', destination: path, publication: backup.unknown ? 'unknown' : 'confirmed',
                        confirmedPath: backup.unknown ? '' : path,
                        candidates: backup.unknown ? [{kind: 'temporary_zip', path: path + '.partial'}, {kind: 'publication_target', path},
                            {kind: 'database_copy', path: 'H:\\合成作業\\copy.sqlite'}, {kind: 'work_directory', path: 'H:\\合成作業'}] : []};
                },
                SelectRestoreArchive: async () => {
                    restore.id = '';
                    if (restore.selection === 'cancel') return {cancelled: true};
                    if (restore.selection !== 'ok') {
                        throw Error('manga-update-manager:api-error:v1:' + JSON.stringify({code: restore.selection, message: '合成エラー'}));
                    }
                    restore.id = 'synthetic-selection';
                    return {id: restore.id, fileName: 'backup.zip', createdAt: '2026-11-02T00:00:00Z', included: 12, omitted: 2};
                },
                CancelRestoreSelection: async (id: unknown) => {
                    if (id !== restore.id) return false;
                    restore.id = '';
                    return true;
                },
                StartRestore: async (id: unknown) => {
                    if (id !== restore.id) throw Error('Synthetic restore selection mismatch');
                    if (restore.status === 'rejected') return {status: restore.status};
                    restore.id = '';
                    while (restore.hold) await new Promise(resolve => setTimeout(resolve, 20));
                    if (restore.status === 'lost') throw Error('Synthetic response lost');
                    return {status: restore.status};
                },
                SelectAndStartBackup: async () => {
                    if (backup.selectionCancelled) return {cancelled: true, executionId: ''};
                    backup.state = backup.hold ? 'running' : 'finished'; saveBackup();
                    return {cancelled: false, executionId: '1'};
                },
                CancelBackup: async (id) => {
                    if (id !== '1' || backup.state !== 'running') throw new Error('Synthetic cancellation mismatch');
                    backup.state = 'cancelling'; saveBackup(); return {executionId: '1', decision: 'accepted'};
                },
                LoadLibrarySnapshot: async () => structuredClone(data),
                LoadDisplaySettings: async () => ({registrationFormVisible: formVisible}),
                LoadWorkListMode: async () => mode,
                SetWorkListMode: async (value) => {
                    if (!['compact', 'rows', 'cards'].includes(String(value))) throw new Error('Invalid synthetic mode');
                    mode = String(value);
                },
                LoadWorkSort: async () => order,
                SetWorkSort: async (value) => {
                    if (!['registration_asc', 'registration_desc', 'title_asc'].includes(String(value))) throw new Error('Unsupported synthetic order');
                    order = String(value);
                },
                LoadTagUsage: async () => structuredClone(data.tags.map((tag) => ({tag,
                    workCount: data.links.filter((link) => link.tagID === tag.id).length}))),
                LoadTagDeletePreview: async (id) => structuredClone(preview(String(id))),
                RenameTag: async (expected, name) => {
                    const tag = currentTag(expected as {id: string; name: string});
                    if (typeof name !== 'string' || !name || data.tags.some((item) => item.id !== tag.id && item.name === name)) throw new Error('Invalid synthetic tag name');
                    tag.name = name;
                    return structuredClone({tag, warnings: []});
                },
                DeleteTag: async (value) => {
                    const expected = value as ReturnType<typeof preview>;
                    const tag = currentTag(expected.tag!);
                    const actual = preview(tag.id);
                    if (expected.works.length !== actual.works.length || expected.works.some((work, i) =>
                        work.id !== actual.works[i].id || work.createdAt !== actual.works[i].createdAt || work.title !== actual.works[i].title)) throw new Error('Synthetic delete preview mismatch');
                    data.tags = data.tags.filter((item) => item.id !== tag.id);
                    data.links = data.links.filter((link) => link.tagID !== tag.id);
                    return structuredClone({tag, warnings: []});
                },
                LoadShowFutureSchedules: async () => true,
                LoadCoverWarnings: async () => [],
                SetRegistrationFormVisible: async (visible) => { formVisible = visible === true; },
            };
            const target = window as unknown as {
                go: unknown; runtime: unknown; __browserTestCalls: string[];
            };
            target.__browserTestCalls = calls;
            target.go = {main: {App: new Proxy(api, {
                get(methods, name: string) {
                    return async (...args: unknown[]) => {
                        calls.push(name);
                        if (!Object.hasOwn(methods, name)) {
                            calls.push(`unsupported:${name}`);
                            throw new Error(`Unsupported synthetic API: ${name}`);
                        }
                        return methods[name](...args);
                    };
                },
            })}};
            target.runtime = {
                Quit: () => calls.push('Quit'),
                EventsOnMultiple: (name: string, _callback: unknown, count: number) => {
                    if (name !== 'cover-selection-finished' || count !== -1) throw new Error('Unsupported synthetic event');
                    calls.push(`subscribe:${name}`);
                    return () => { calls.push(`unsubscribe:${name}`); };
                },
            };
        }, scenario === 'visual' ? visualSnapshot : scenario === 'operations' ? operationSnapshot : snapshot);
        await use(page);
        const unsupported = await page.evaluate(() =>
            (window as unknown as {__browserTestCalls?: string[]}).__browserTestCalls?.filter((name) => name.startsWith('unsupported:')) ?? []);
        expect(unsupported, 'Synthetic APIs must be implemented explicitly').toEqual([]);
        expect(problems, 'Unexpected page errors or network access').toEqual([]);
    },
});

export {expect} from '@playwright/test';
