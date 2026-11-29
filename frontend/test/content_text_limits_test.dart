import 'dart:convert';
import 'dart:typed_data';

import 'package:drift/drift.dart' show Value;
import 'package:drift/native.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:frontend/core/storage/app_database.dart' as db;
import 'package:frontend/core/storage/session_storage.dart';
import 'package:frontend/features/decks/data/csv_import_service.dart';
import 'package:frontend/features/decks/data/deck_repository.dart';
import 'package:frontend/features/decks/model/content_text_limits.dart';
import 'package:frontend/features/decks/model/csv_import_models.dart';
import 'package:frontend/features/decks/presentation/create_deck_page.dart';

class TextTestStorage extends SessionStorage {
  @override
  Future<String?> readUserId() async => 'test-user';
}

String boundary(int limit) => '界' * (limit ~/ 3) + 'a' * (limit % 3);

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test('UTF-8 boundaries and per-field legacy allowance match the API', () {
    final description = boundary(ContentTextLimits.descriptionBytes);
    final card = boundary(ContentTextLimits.cardTextBytes);
    expect(ContentTextLimits.descriptionError(' $description '), isNull);
    expect(
      ContentTextLimits.descriptionError('$description界'),
      contains('4096'),
    );
    expect(ContentTextLimits.cardError(card, 'Front'), isNull);
    expect(ContentTextLimits.cardError('$card界', 'Front'), contains('16384'));
    final old = '$card界界';
    expect(ContentTextLimits.cardError(old, 'Front', previous: old), isNull);
    expect(
      ContentTextLimits.cardError('$card界', 'Front', previous: old),
      isNull,
    );
    expect(
      ContentTextLimits.cardError('$old界', 'Front', previous: old),
      contains('Keep or shorten'),
    );
  });

  late db.AppDatabase database;
  late DeckRepository repository;
  setUp(() {
    database = db.AppDatabase.forTesting(NativeDatabase.memory());
    repository = DeckRepository(database: database, storage: TextTestStorage());
  });
  tearDown(() async => database.close());

  test(
    'offline creation and CSV import reject oversized fields atomically',
    () async {
      final description = boundary(ContentTextLimits.descriptionBytes);
      await expectLater(
        repository.createDeckOffline(
          title: 'topic',
          description: '$description界',
          isPublic: false,
        ),
        throwsA(isA<StateError>()),
      );
      expect(await database.select(database.decks).get(), isEmpty);
      expect(await database.select(database.syncQueueItems).get(), isEmpty);
      final deckId = await repository.createDeckOffline(
        title: 'topic',
        description: description,
        isPublic: false,
      );
      final card = boundary(ContentTextLimits.cardTextBytes);
      for (final frontOversized in [true, false]) {
        await expectLater(
          repository.createCardOffline(
            deckId: deckId,
            front: frontOversized ? '$card界' : 'front',
            back: frontOversized ? 'back' : '$card界',
          ),
          throwsA(isA<StateError>()),
        );
        await expectLater(
          repository.importCardsOffline(
            deckId: deckId,
            cards: [
              const CsvCardDraft(front: 'valid', back: 'valid', sourceRow: 2),
              CsvCardDraft(
                front: frontOversized ? '$card界' : 'front',
                back: frontOversized ? 'back' : '$card界',
                sourceRow: 3,
              ),
            ],
          ),
          throwsA(
            isA<StateError>().having(
              (e) => e.message,
              'message',
              contains('CSV row 3'),
            ),
          ),
        );
      }
      expect(await database.select(database.cards).get(), isEmpty);
      expect((await database.select(database.syncQueueItems).get()).length, 1);
      await repository.createCardOffline(
        deckId: deckId,
        front: card,
        back: card,
      );
      await repository.importCardsOffline(
        deckId: deckId,
        cards: [CsvCardDraft(front: card, back: card, sourceRow: 2)],
      );
      expect((await database.select(database.cards).get()).length, 2);
    },
  );

  test(
    'legacy edits retain or reduce text and reject growth before any write',
    () async {
      final deckId = await repository.createDeckOffline(
        title: 'topic',
        isPublic: false,
      );
      final cardId = await repository.createCardOffline(
        deckId: deckId,
        front: 'front',
        back: 'back',
      );
      final description = '${boundary(ContentTextLimits.descriptionBytes)}界界';
      final front = '${boundary(ContentTextLimits.cardTextBytes)}界界';
      final back = '${boundary(ContentTextLimits.cardTextBytes)}😀😀';
      await (database.update(database.decks)..where(
        (t) => t.id.equals(deckId),
      )).write(db.DecksCompanion(description: Value(description)));
      await (database.update(database.cards)..where(
        (t) => t.id.equals(cardId),
      )).write(db.CardsCompanion(front: Value(front), back: Value(back)));
      await repository.updateDeckOffline(
        deckId: deckId,
        title: 'renamed',
        description: description,
        isPublic: false,
      );
      await repository.updateCardOffline(
        cardId: cardId,
        front: front,
        back: back,
      );
      final shorterDescription = description.substring(
        0,
        description.length - 1,
      );
      final shorterFront = front.substring(0, front.length - 1);
      await repository.updateDeckOffline(
        deckId: deckId,
        title: 'renamed',
        description: shorterDescription,
        isPublic: false,
      );
      await repository.updateCardOffline(
        cardId: cardId,
        front: shorterFront,
        back: back,
      );
      final queueSize =
          (await database.select(database.syncQueueItems).get()).length;
      await expectLater(
        repository.updateDeckOffline(
          deckId: deckId,
          title: 'lost',
          description: description,
          isPublic: true,
        ),
        throwsA(isA<StateError>()),
      );
      await expectLater(
        repository.updateCardOffline(cardId: cardId, front: front, back: back),
        throwsA(isA<StateError>()),
      );
      await expectLater(
        repository.updateCardOffline(
          cardId: cardId,
          front: shorterFront,
          back: '$back😀',
        ),
        throwsA(isA<StateError>()),
      );
      final deck = await database.select(database.decks).getSingle();
      final card = await database.select(database.cards).getSingle();
      expect(deck.title, 'renamed');
      expect(deck.description, shorterDescription);
      expect(deck.isPublic, false);
      expect(card.front, shorterFront);
      expect(card.back, back);
      expect(
        (await database.select(database.syncQueueItems).get()).length,
        queueSize,
      );
    },
  );

  test('CSV preview identifies the oversized row and field before import', () {
    const service = CsvImportService();
    final card = boundary(ContentTextLimits.cardTextBytes);
    CsvImportPreview parse(String front, String back) =>
        service.validateCsvBytes(
          Uint8List.fromList(utf8.encode('Front,Back\n$front,$back')),
          fileName: 'cards.csv',
          existingCardCount: 0,
          maxCardsAllowed: 50,
        );
    expect(parse(card, card).cards.length, 1);
    expect(
      () => parse('$card界', 'back'),
      throwsA(
        isA<CsvImportException>().having(
          (e) => e.message,
          'message',
          contains('Row 2: Front'),
        ),
      ),
    );
    expect(
      () => parse('front', '$card界'),
      throwsA(
        isA<CsvImportException>().having(
          (e) => e.message,
          'message',
          contains('Row 2: Back'),
        ),
      ),
    );
  });

  testWidgets(
    'create form keeps oversized description and shows a field error',
    (tester) async {
      await tester.pumpWidget(
        ProviderScope(
          overrides: [deckRepositoryProvider.overrideWithValue(repository)],
          child: const MaterialApp(home: CreateDeckPage()),
        ),
      );
      final fields = find.byType(TextFormField);
      final description = '${boundary(ContentTextLimits.descriptionBytes)}界';
      await tester.enterText(fields.at(0), 'topic');
      await tester.enterText(fields.at(1), description);
      await tester.tap(find.widgetWithText(FilledButton, 'Create deck'));
      await tester.pumpAndSettle();
      expect(find.textContaining('4096 UTF-8 bytes'), findsOneWidget);
      expect(
        tester.widget<TextFormField>(fields.at(1)).controller!.text,
        description,
      );
      await tester.runAsync(() async {
        expect(await database.select(database.decks).get(), isEmpty);
        expect(await database.select(database.syncQueueItems).get(), isEmpty);
      });
    },
  );
}
