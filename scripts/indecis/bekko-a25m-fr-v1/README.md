# bekko-a25m-fr-v1

A text embedding model of 384 dimensions for French retrieval, in the format
of [indecis](https://github.com/bornholm/indecis). It is
[bekko-embedding-v1-a25m](https://huggingface.co/hotchpotch/bekko-embedding-v1-a25m)
trained to reproduce the similarities of
[mDenseOn](https://huggingface.co/lightonai/mDenseOn), and costs the same to
run as the former.

## License

The model is shared under the
[Creative Commons Attribution-ShareAlike 4.0 International license](https://creativecommons.org/licenses/by-sa/4.0/),
whose text is in `LICENSE.txt`: part of its training texts are under a
ShareAlike license. The license of RAG does not cover this model, nor the
reverse.

It modifies bekko-embedding-v1-a25m, by Yuichi Tateno, under the MIT license.
mDenseOn, by LightOn, is under Apache 2.0; none of its weights are included.

## Training data

24,224 pairs of a query and a passage, one pass, December 2026. The loss is
the divergence between the similarities of the two models within a batch; no
label is used.

| Source | Pairs | License |
|---|---|---|
| [French codes, LEGI](https://www.data.gouv.fr/datasets/legi-codes-lois-et-reglements-consolides), DILA, through [LeMoussel/LEGI](https://huggingface.co/datasets/LeMoussel/LEGI) of 14 April 2025 | 5,496 | Licence Ouverte |
| [Written questions, 17th legislature](https://data.assemblee-nationale.fr), Assemblee nationale, retrieved in November 2026 | 5,990 | Licence Ouverte |
| French Wikipedia articles, by their contributors, through [MLDR](https://huggingface.co/datasets/Shitao/MLDR) | 6,273 | CC BY-SA |
| [MDN Web Docs](https://github.com/mdn/translated-content), French, by Mozilla contributors | about 3,900 | CC BY-SA 2.5 |
| [Kubernetes documentation](https://github.com/kubernetes/website), French and English, by The Kubernetes Authors | about 1,920 | CC BY 4.0 |
| [React documentation](https://github.com/reactjs/fr.react.dev), French, by its contributors | about 410 | CC BY 4.0 |
| [Vue documentation](https://github.com/vuejs-translations/docs-fr), French, by Yuxi (Evan) You and its contributors | about 250 | CC BY 4.0 |

The passages are excerpts, some stripped of their markup. Most queries are
section titles or the written questions themselves; 5,492 were written by
DeepSeek V4.1 Flash from Wikipedia and Assemblee nationale passages.

## Evaluation

nDCG@10 of exact dense search, documents scored by their best passage. The
expected documents of the Assemblee nationale questions were left out of the
training; BSARD, SciFact, NFCorpus and our projects are not part of it. An
overlap between the Wikipedia passages and those of SQuAD was not checked.

| Corpus | bekko-embedding-v1-a25m | bekko-a25m-fr-v1 | mDenseOn |
|---|---|---|---|
| BSARD, Belgian law articles | 0.356 | **0.399** | 0.437 |
| Technical documentation of our projects, in French | 0.506 | **0.548** | 0.597 |
| Assemblee nationale, long questions | 0.758 | **0.775** | 0.763 |
| Assemblee nationale, short questions | 0.700 | 0.704 | 0.712 |
| SciFact, queries in French | 0.591 | **0.633** | |
| SQuAD, French | 0.797 | **0.815** | |
| SciFact, English | 0.721 | 0.709 | |
| NFCorpus, English | 0.345 | 0.342 | |

In bold, the gains whose 95 % confidence interval excludes zero; the two
losses in English are within the noise. The gains mostly vanish when a
full-text ranking is fused at equal weight: the indexing profile
`bekko-a25m-fr-384-v1` of RAG weighs the vector ranking at 0.8.

## Use

```bash
indecis-serve -model bekko-a25m-fr-v1=<directory> -max-len 512
```

Its vectors are not comparable with those of bekko-embedding-v1-a25m: index
and query with the same model.
