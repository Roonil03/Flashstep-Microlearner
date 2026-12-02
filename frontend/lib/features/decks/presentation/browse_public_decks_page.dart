import 'library_heading.dart';
import '../../../app/theme/study_colors.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../app/router.dart';
import '../../../core/network/api_errors.dart';
import '../data/deck_repository.dart';

class BrowsePublicDecksPage extends ConsumerStatefulWidget {
  const BrowsePublicDecksPage({super.key});

  @override
  ConsumerState<BrowsePublicDecksPage> createState() =>
      _BrowsePublicDecksPageState();
}

class _BrowsePublicDecksPageState extends ConsumerState<BrowsePublicDecksPage> {
  bool _loading = true;
  String? _error;
  List<PublicDeckSummary> _decks = const [];
  final Set<String> _downloadingDeckIds = <String>{};
  final TextEditingController _searchController = TextEditingController();
  int _searchRevision = 0;
  String _loadedQuery = '';
  String? _nextCursor;
  bool _loadingMore = false;
  String? _pageError;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _loadPublicDecks();
    });
  }

  @override
  void dispose() {
    _searchController.dispose();
    super.dispose();
  }

  Future<void> _loadPublicDecks() async {
    if (!mounted) return;
    final revision = ++_searchRevision;
    final query = _searchController.text.trim();
    setState(() {
      _loading = true;
      _error = null;
      _nextCursor = null;
      _pageError = null;
      _loadingMore = false;
    });

    try {
      final page = await ref
          .read(deckRepositoryProvider)
          .fetchPublicDeckPage(query: query);
      if (!mounted || revision != _searchRevision) return;
      setState(() {
        _decks = page.decks;
        _nextCursor = page.nextCursor;
        _loading = false;
        _loadedQuery = query;
      });
    } catch (e) {
      if (!mounted || revision != _searchRevision) return;
      setState(() {
        _error = networkErrorMessage(e);
        _loading = false;
      });
    }
  }

  Future<void> _loadMore() async {
    final cursor = _nextCursor;
    if (_loading || _loadingMore || cursor == null) return;
    final revision = _searchRevision;
    setState(() { _loadingMore = true; _pageError = null; });
    try {
      final page = await ref.read(deckRepositoryProvider)
          .fetchPublicDeckPage(query: _loadedQuery, cursor: cursor);
      if (!mounted || revision != _searchRevision) return;
      setState(() {
        final seen = _decks.map((deck) => deck.id).toSet();
        _decks = [..._decks, ...page.decks.where((deck) => seen.add(deck.id))];
        _nextCursor = page.nextCursor;
        _loadingMore = false;
      });
    } catch (error) {
      if (!mounted || revision != _searchRevision) return;
      setState(() { _pageError = networkErrorMessage(error); _loadingMore = false; });
    }
  }

  void _clearSearch() {
    _searchController.clear();
    _loadPublicDecks();
  }

  Future<void> _downloadDeck(PublicDeckSummary deck) async {
    final confirmed =
        await showDialog<bool>(
          context: context,
          builder: (context) {
            return AlertDialog(
              title: const Text('Add this deck to your library?'),
              content: Text(
                'This will create a separate copy of "${deck.title}" in your account. You can edit your copy without changing the original. ',
              ),
              actions: [
                TextButton(
                  onPressed: () => Navigator.of(context).pop(false),
                  child: const Text('Cancel'),
                ),
                FilledButton(
                  onPressed: () => Navigator.of(context).pop(true),
                  child: const Text('Add to my decks'),
                ),
              ],
            );
          },
        ) ??
        false;

    if (!confirmed) return;

    setState(() {
      _downloadingDeckIds.add(deck.id);
    });

    try {
      final newDeckId = await ref
          .read(deckRepositoryProvider)
          .downloadPublicDeck(deck.id);
      if (!mounted) return;

      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text('"${deck.title}" was added to your decks.'),
          persist: MediaQuery.accessibleNavigationOf(context),
          behavior: SnackBarBehavior.floating,
          action: SnackBarAction(
            label: 'Open',
            onPressed: () {
              Navigator.of(
                context,
              ).pushNamed(AppRoutes.deckDetail, arguments: newDeckId);
            },
          ),
        ),
      );
    } catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(networkErrorMessage(e)),
          behavior: SnackBarBehavior.floating,
        ),
      );
    } finally {
      if (mounted) {
        setState(() {
          _downloadingDeckIds.remove(deck.id);
        });
      }
    }
  }

  String _subtitle(PublicDeckSummary deck) {
    final description = deck.description?.trim();
    if (description != null && description.isNotEmpty) {
      return description;
    }
    return 'By ${deck.ownerUsername}';
  }

  String _meta(PublicDeckSummary deck) {
    final cardLabel =
        deck.cardCount == 1 ? '1 card' : '${deck.cardCount} cards';
    return '$cardLabel • By ${deck.ownerUsername}';
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: const Text('Public decks'),
        actions: [
          IconButton(
            onPressed: _loading ? null : _loadPublicDecks,
            icon: const Icon(Icons.refresh),
            tooltip: 'Refresh',
          ),
        ],
      ),
      body: Column(
        children: [
          Padding(
            padding: const EdgeInsets.all(16),
            child: TextField(
              controller: _searchController,
              decoration: InputDecoration(
                hintText: 'Search decks...',
                prefixIcon: const Icon(Icons.search),
                border: OutlineInputBorder(
                  borderRadius: BorderRadius.circular(12),
                ),
                suffixIcon: IconButton(
                  tooltip: 'Clear public deck search',
                  icon: const Icon(Icons.clear),
                  onPressed: _clearSearch,
                ),
              ),
              onSubmitted: (_) => _loadPublicDecks(),
            ),
          ),
          Expanded(
            child: Builder(
              builder: (context) {
                if (_loading) {
                  return const Center(child: CircularProgressIndicator());
                }

                if (_error != null) {
                  final isOffline =
                      _error!.toLowerCase().contains('socketexception') ||
                      _error!.toLowerCase().contains('failed host lookup') ||
                      _error!.toLowerCase().contains('clientexception');
                  if (isOffline) {
                    return Center(
                      child: Padding(
                        padding: const EdgeInsets.all(24),
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            const Icon(
                              Icons.wifi_off_rounded,
                              size: 64,
                              color: Colors.grey,
                            ),
                            const SizedBox(height: 16),
                            Text(
                              'No Internet Connection',
                              style: Theme.of(context).textTheme.titleLarge
                                  ?.copyWith(fontWeight: FontWeight.bold),
                              textAlign: TextAlign.center,
                            ),
                            const SizedBox(height: 8),
                            const Text(
                              'You need an active internet connection to browse and search for public decks. Please check your network and try again.',
                              textAlign: TextAlign.center,
                            ),
                            const SizedBox(height: 24),
                            FilledButton.icon(
                              onPressed: _loadPublicDecks,
                              icon: const Icon(Icons.refresh),
                              label: const Text('Try again'),
                            ),
                          ],
                        ),
                      ),
                    );
                  }

                  return Center(
                    child: Padding(
                      padding: const EdgeInsets.all(24),
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          const Icon(Icons.cloud_off_outlined, size: 48),
                          const SizedBox(height: 16),
                          Text(_error!, textAlign: TextAlign.center),
                          const SizedBox(height: 16),
                          FilledButton(
                            onPressed: _loadPublicDecks,
                            child: const Text('Try again'),
                          ),
                        ],
                      ),
                    ),
                  );
                }

                if (_decks.isEmpty) {
                  return RefreshIndicator(
                    onRefresh: _loadPublicDecks,
                    child: ListView(
                      physics: const AlwaysScrollableScrollPhysics(),
                      padding: const EdgeInsets.all(24),
                      children: [
                        const SizedBox(height: 120),
                        const Icon(Icons.public_off_outlined, size: 52),
                        const SizedBox(height: 16),
                        Text(
                          _loadedQuery.isNotEmpty
                              ? 'No public decks match "$_loadedQuery".'
                              : 'No public decks available right now.',
                          textAlign: TextAlign.center,
                          style: Theme.of(context).textTheme.titleLarge
                              ?.copyWith(fontWeight: FontWeight.w700),
                        ),
                        if (_loadedQuery.isNotEmpty) ...[
                          const SizedBox(height: 8),
                          const Text(
                            'Try another search or clear it to browse all public decks.',
                            textAlign: TextAlign.center,
                          ),
                          const SizedBox(height: 16),
                          Center(
                            child: OutlinedButton.icon(
                              onPressed: _clearSearch,
                              icon: const Icon(Icons.clear),
                              label: const Text('Clear search'),
                            ),
                          ),
                        ],
                      ],
                    ),
                  );
                }

                return RefreshIndicator(
                  onRefresh: _loadPublicDecks,
                  child: ListView.separated(
                    padding: EdgeInsets.fromLTRB(
                      _pageInset(context),
                      16,
                      _pageInset(context),
                      24,
                    ),
                    itemCount: _decks.length + 1 + (_nextCursor != null ? 1 : 0),
                    separatorBuilder: (_, __) => const Divider(height: 1),
                    itemBuilder: (context, index) {
                      if (index == 0) {
                        return LibraryHeading(
                          title: 'Public decks',
                          description:
                              'Find a topic and add an editable copy to your library.',
                          count: '${_decks.length} results',
                        );
                      }
                      if (index == _decks.length + 1) {
                        return Padding(
                          padding: const EdgeInsets.all(16),
                          child: Column(children: [
                            if (_pageError != null) Text(_pageError!),
                            FilledButton(
                              onPressed: _loadingMore ? null : _loadMore,
                              child: Text(_loadingMore ? 'Loading…' : 'Load more'),
                            ),
                          ]),
                        );
                      }
                      final deck = _decks[index - 1];
                      final downloading = _downloadingDeckIds.contains(deck.id);
                      return Material(
                        color: Colors.transparent,
                        child: ListTile(
                          contentPadding: const EdgeInsets.symmetric(
                            horizontal: 4,
                            vertical: 16,
                          ),
                          title: Text(
                            deck.title,
                            style: TextStyle(
                              color:
                                  context.studyTone(StudyArea.library).accent,
                              fontWeight: FontWeight.w700,
                            ),
                          ),
                          subtitle: Padding(
                            padding: const EdgeInsets.only(top: 8),
                            child: Column(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Text(_subtitle(deck)),
                                const SizedBox(height: 6),
                                Text(
                                  _meta(deck),
                                  style: Theme.of(context).textTheme.bodySmall,
                                ),
                                const SizedBox(height: 12),
                                Align(
                                  alignment: Alignment.bottomRight,
                                  child:
                                      downloading
                                          ? const SizedBox(
                                            width: 48,
                                            height: 48,
                                            child: Center(
                                              child: CircularProgressIndicator(
                                                strokeWidth: 2,
                                              ),
                                            ),
                                          )
                                          : FilledButton.icon(
                                            onPressed:
                                                () => _downloadDeck(deck),
                                            icon: const Icon(Icons.add),
                                            label: const Text(
                                              'Add to my decks',
                                            ),
                                          ),
                                ),
                              ],
                            ),
                          ),
                        ),
                      );
                    },
                  ),
                );
              },
            ),
          ),
        ],
      ),
    );
  }
}

double _pageInset(BuildContext context) {
  final width = MediaQuery.sizeOf(context).width;
  return width > 1080 ? (width - 1048) / 2 : 16;
}
