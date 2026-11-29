import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:frontend/features/decks/data/deck_repository.dart';
import 'package:frontend/features/decks/presentation/browse_public_decks_page.dart';

class PagedPublicDeckRepository extends Fake implements DeckRepository {
  int pageRequests = 0;
  final downloads = <String>[];

  @override
  Future<PublicDeckPage> fetchPublicDeckPage({
    String? query,
    String? cursor,
  }) async {
    pageRequests++;
    expect(query, '');
    expect(cursor, isNull);
    return PublicDeckPage([
      PublicDeckSummary(
        id: 'source',
        userId: 'owner',
        title: 'Shared deck',
        description: 'A public example',
        ownerUsername: 'Teacher',
        cardCount: 2,
        updatedAt: DateTime.utc(2026),
        version: 1,
      ),
    ], null);
  }

  @override
  Future<String> downloadPublicDeck(String sourceDeckId) async {
    downloads.add(sourceDeckId);
    return 'my-copy';
  }
}

void main() {
  testWidgets('paged public decks require explicit copy confirmation', (
    tester,
  ) async {
    final repository = PagedPublicDeckRepository();
    await tester.pumpWidget(
      ProviderScope(
        overrides: [deckRepositoryProvider.overrideWithValue(repository)],
        child: const MaterialApp(home: BrowsePublicDecksPage()),
      ),
    );
    await tester.pumpAndSettle();
    expect(repository.pageRequests, 1);
    expect(find.text('Shared deck'), findsOneWidget);
    await tester.tap(find.text('Add to my decks'));
    await tester.pumpAndSettle();
    expect(repository.downloads, isEmpty);
    expect(
      find.textContaining('without changing the original'),
      findsOneWidget,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(repository.downloads, isEmpty);
    await tester.tap(find.text('Add to my decks'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Add to my decks'));
    await tester.pumpAndSettle();
    expect(repository.downloads, ['source']);
    expect(find.textContaining('was added to your decks'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });
}
