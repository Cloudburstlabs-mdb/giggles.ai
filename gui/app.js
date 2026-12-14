// Giggles.ai Meme Search Application
// Client-side app that loads a meme manifest (JSON) and lets the user search,
// sort, filter, and page through the results. The manifest is produced by the
// crawler (see `crawler -gen-manifest`) and served alongside these files, or
// from S3. Pure logic lives in memeLogic.js so it can be unit-tested.

import {
    parseManifest,
    filterMemes,
    sortMemes,
    paginate,
    getPaginationInfo,
    sourceLink,
    manifestCandidates,
    portalConfig,
    authFailure,
} from './memeLogic.js';

// Read a <meta name="..."> value set by scripts/publish-staging.sh, or ''.
function meta(name) {
    return document.querySelector(`meta[name="${name}"]`)?.getAttribute('content') ?? '';
}

// Where to load memes from. Precedence:
//   1. window.GIGGLES_MANIFEST_URL, an explicit override (e.g. an S3 URL), alone.
//   2. <meta name="giggles-manifest">, set on staging, alone: one fetch.
//   3. ./memes.local.json (the gitignored local crawl), then ./memes.json (the
//      committed sample), so a fresh checkout still renders something.
const MANIFEST_URLS = manifestCandidates({
    windowUrl: window.GIGGLES_MANIFEST_URL,
    metaUrl: meta('giggles-manifest'),
});

// The portal's sign-in links when hosted behind it (staging), otherwise null.
const PORTAL = portalConfig(
    { authBase: meta('giggles-auth-base'), home: meta('giggles-home') },
    window.location,
);

// A manifest request the portal refused: the session lapsed or the address is
// not allowed. Not worth trying another candidate URL.
class AuthError extends Error {
    constructor(kind) {
        super(kind);
        this.kind = kind;
    }
}

class MemeSearchApp {
    constructor(manifestUrls = MANIFEST_URLS, portal = PORTAL) {
        this.portal = portal;
        this.manifestUrls = Array.isArray(manifestUrls) ? manifestUrls : [manifestUrls];
        this.currentPage = 1;
        this.itemsPerPage = 12;
        this.currentMemes = [];
        this.filteredMemes = [];
        this.sortOrder = 'newest';
        this.searchTerm = '';

        this.initializeElements();
        this.renderPortalNav();
        this.attachEventListeners();
        this.loadInitialMemes();
    }

    initializeElements() {
        this.searchInput = document.getElementById('searchInput');
        this.searchButton = document.getElementById('searchButton');
        this.sortSelect = document.getElementById('sortSelect');
        this.loadingIndicator = document.getElementById('loadingIndicator');
        this.errorMessage = document.getElementById('errorMessage');
        this.memeGrid = document.getElementById('memeGrid');
        this.noResults = document.getElementById('noResults');
        this.pagination = document.getElementById('pagination');
        this.prevButton = document.getElementById('prevButton');
        this.nextButton = document.getElementById('nextButton');
        this.pageInfo = document.getElementById('pageInfo');
        this.imageModal = document.getElementById('imageModal');
        this.modalImage = document.getElementById('modalImage');
        this.modalSource = document.getElementById('modalSource');
        this.modalClose = document.querySelector('.modal-close');
        this.portalNav = document.getElementById('portalNav');
    }

    // Portal home and sign-out links, shown only when hosted behind the portal.
    renderPortalNav() {
        if (!this.portal || !this.portalNav) return;
        if (this.portal.home) this.portalNav.appendChild(this.link(this.portal.home, 'Portal'));
        this.portalNav.appendChild(this.link(this.portal.logout, 'Sign out'));
        this.portalNav.classList.remove('hidden');
    }

    link(href, label) {
        const a = document.createElement('a');
        a.href = href;
        a.textContent = label;
        return a;
    }

    attachEventListeners() {
        // Search functionality
        this.searchButton.addEventListener('click', () => this.performSearch());
        this.searchInput.addEventListener('keypress', (e) => {
            if (e.key === 'Enter') {
                this.performSearch();
            }
        });

        // Sort functionality
        this.sortSelect.addEventListener('change', (e) => {
            this.sortOrder = e.target.value;
            this.currentPage = 1;
            this.applySortAndFilter();
        });

        // Pagination
        this.prevButton.addEventListener('click', () => this.goToPreviousPage());
        this.nextButton.addEventListener('click', () => this.goToNextPage());

        // Modal
        this.modalClose.addEventListener('click', () => this.closeModal());
        this.imageModal.addEventListener('click', (e) => {
            if (e.target === this.imageModal) {
                this.closeModal();
            }
        });

        // Close modal on Escape key
        document.addEventListener('keydown', (e) => {
            if (e.key === 'Escape' && !this.imageModal.classList.contains('hidden')) {
                this.closeModal();
            }
        });
    }

    // Try each candidate manifest URL in order, returning the parsed JSON of the
    // first one that loads. A missing (e.g. 404) or invalid manifest falls
    // through to the next candidate; only when all fail do we throw.
    async fetchManifest() {
        const errors = [];
        for (const url of this.manifestUrls) {
            try {
                const response = await fetch(url, { cache: 'no-cache' });
                const auth = authFailure(response.status);
                if (auth) throw new AuthError(auth);
                if (!response.ok) {
                    throw new Error(`HTTP ${response.status}`);
                }
                return await response.json();
            } catch (error) {
                if (error instanceof AuthError) throw error;
                errors.push(`${url} (${error.message})`);
            }
        }
        throw new Error(`No manifest could be loaded. Tried: ${errors.join(', ')}`);
    }

    async loadInitialMemes() {
        this.showLoading();

        try {
            const data = await this.fetchManifest();
            this.currentMemes = parseManifest(data);

            if (this.currentMemes.length === 0) {
                this.showError('No memes are available yet. Run the crawler to collect some!');
            }
            this.applySortAndFilter();
        } catch (error) {
            this.currentMemes = [];
            this.filteredMemes = [];
            this.renderMemes();
            if (error instanceof AuthError && this.portal) {
                this.showAuthError(error.kind);
            } else {
                this.showError(
                    'Could not load memes. ' +
                    'Make sure a memes.json manifest is served here (see docs/GUI.md).'
                );
            }
            console.error('Error loading memes:', error);
        } finally {
            this.hideLoading();
        }
    }

    performSearch() {
        this.searchTerm = this.searchInput.value.trim().toLowerCase();
        this.currentPage = 1;
        this.applySortAndFilter();
    }

    applySortAndFilter() {
        // Filter then sort using the pure logic helpers. Reading the search term
        // from state keeps it applied when only the sort order changes.
        const filtered = filterMemes(this.currentMemes, this.searchTerm);
        this.filteredMemes = sortMemes(filtered, this.sortOrder);
        this.renderMemes();
    }

    renderMemes() {
        this.memeGrid.innerHTML = '';

        if (this.filteredMemes.length === 0) {
            this.noResults.classList.remove('hidden');
            this.pagination.classList.add('hidden');
            return;
        }

        this.noResults.classList.add('hidden');
        this.pagination.classList.remove('hidden');

        const pageMemes = paginate(this.filteredMemes, this.currentPage, this.itemsPerPage);
        pageMemes.forEach((meme) => {
            this.memeGrid.appendChild(this.createMemeCard(meme));
        });

        this.updatePagination();
    }

    createMemeCard(meme) {
        const card = document.createElement('div');
        card.className = 'meme-card';
        card.addEventListener('click', () => this.openModal(meme));

        // Build the DOM imperatively rather than via innerHTML so that meme.url
        // and other fields can't break out of the attribute context and inject
        // markup. Assigning to .src treats the value strictly as a URL.
        const img = document.createElement('img');
        img.className = 'meme-image';
        img.loading = 'lazy';
        img.alt = meme.title;
        img.src = meme.url;
        // Swap in a same-origin placeholder rather than another image URL: a
        // third-party fallback is blocked by a strict CSP (img-src 'self'), and
        // each blocked load re-fires 'error', looping.
        img.addEventListener('error', () => {
            const missing = document.createElement('div');
            missing.className = 'meme-image meme-image-missing';
            missing.textContent = 'Image not available';
            img.replaceWith(missing);
            this.checkSession();
        }, { once: true });

        const info = document.createElement('div');
        info.className = 'meme-info';

        const title = document.createElement('div');
        title.className = 'meme-title';
        title.textContent = meme.title;

        const source = document.createElement('div');
        source.className = 'meme-source';
        this.fillSource(source, meme.source);

        info.appendChild(title);
        info.appendChild(source);
        card.appendChild(img);
        card.appendChild(info);

        return card;
    }

    // Write "Source: …" into el, as a link to the page the meme was found on
    // when the source is a web URL. The link opens in a new tab and doesn't
    // also open the card's modal.
    fillSource(el, source) {
        el.replaceChildren('Source: ');
        const link = sourceLink(source);
        if (!link) {
            el.append(source);
            return;
        }
        const a = document.createElement('a');
        a.href = link.href;
        a.textContent = link.label;
        a.target = '_blank';
        a.rel = 'noopener noreferrer';
        a.addEventListener('click', (e) => e.stopPropagation());
        el.append(a);
    }

    openModal(meme) {
        this.modalImage.src = meme.url;
        this.modalImage.alt = meme.title;
        this.fillSource(this.modalSource, meme.source);
        this.modalSource.append(` | ${meme.uploadedAt.toLocaleDateString()}`);
        this.imageModal.classList.remove('hidden');
        document.body.style.overflow = 'hidden'; // Prevent background scrolling
    }

    closeModal() {
        this.imageModal.classList.add('hidden');
        document.body.style.overflow = ''; // Restore scrolling
    }

    updatePagination() {
        const info = getPaginationInfo(
            this.filteredMemes.length,
            this.currentPage,
            this.itemsPerPage
        );
        this.pageInfo.textContent = info.label;
        this.prevButton.disabled = !info.hasPrev;
        this.nextButton.disabled = !info.hasNext;
    }

    goToPreviousPage() {
        if (this.currentPage > 1) {
            this.currentPage--;
            this.renderMemes();
            window.scrollTo({ top: 0, behavior: 'smooth' });
        }
    }

    goToNextPage() {
        const { totalPages } = getPaginationInfo(
            this.filteredMemes.length,
            this.currentPage,
            this.itemsPerPage
        );
        if (this.currentPage < totalPages) {
            this.currentPage++;
            this.renderMemes();
            window.scrollTo({ top: 0, behavior: 'smooth' });
        }
    }

    showLoading() {
        this.loadingIndicator.classList.remove('hidden');
        this.errorMessage.classList.add('hidden');
    }

    hideLoading() {
        this.loadingIndicator.classList.add('hidden');
    }

    showError(message) {
        this.errorMessage.textContent = message;
        this.errorMessage.classList.remove('hidden');
    }

    // An image failed. Behind the portal that is usually a lapsed session
    // (images are lazy-loaded long after the page), and an <img> cannot see the
    // status, so ask once with a cheap request and offer sign-in if refused.
    async checkSession() {
        if (!this.portal || this.sessionChecked) return;
        this.sessionChecked = true;
        try {
            const response = await fetch(this.manifestUrls[0], { method: 'HEAD', cache: 'no-store' });
            const auth = authFailure(response.status);
            if (auth) this.showAuthError(auth);
            else this.sessionChecked = false; // a genuinely missing image; check again next time
        } catch {
            this.sessionChecked = false;
        }
    }

    // The portal refused the manifest: offer the way back in (or out).
    showAuthError(kind) {
        const signedOut = kind === 'signed-out';
        this.showError(signedOut
            ? 'Your session has ended. '
            : 'This account is not allowed to view giggles. ');
        this.errorMessage.appendChild(signedOut
            ? this.link(this.portal.login, 'Sign in again')
            : this.link(this.portal.logout, 'Sign out'));
    }
}

// Initialize the application when the DOM is ready.
document.addEventListener('DOMContentLoaded', () => {
    new MemeSearchApp();
});

export { MemeSearchApp };
