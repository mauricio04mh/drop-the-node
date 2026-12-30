# E3 · Todos los pares de fallos

Comprueba el objetivo de tolerancia de `decisions.md` («Modelo de fallos»): con **dos componentes caídos a la vez**, el cliente sigue funcionando y el sistema vuelve solo a su redundancia.

Las predicciones de este documento se escribieron **antes** de ejecutar el experimento.

## Escenario

Cinco nodos (S = 5, N = 3), cada uno en su contenedor. Cinco tipos de fallo, combinados de dos en dos y también cada uno consigo mismo: **15 pares**, más una ejecución de control sin fallos.

| Fallo | Orden de `cluster.sh` | Qué representa | ¿Vuelve solo? |
|---|---|---|---|
| `crash` | `crash` | Muere el proceso del almacén; el nodo sigue | Sí, lo arranca su supervisor |
| `kill` | `kill` | Se apaga el nodo entero | No, hasta `start` |
| `freeze` | `freeze` | El almacén se cuelga: acepta conexiones y no responde | No, hasta `resume` |
| `lose-disk` | `lose-disk` | El nodo vuelve con el disco vacío | Sí, pero sin datos |
| `isolate` | `partition` | La red deja al nodo solo, sin los demás ni el cliente | No, hasta `heal` |

Los dos fallos se provocan en **dos almacenes que guardan una copia del mismo segmento**, uno que todavía no se ha pedido cuando empieza el fallo. Es el peor caso: de ese segmento queda una sola copia accesible.

## Carga

Tres clientes a la vez, desde antes del primer fallo:

- uno reproduce una pista de 60 s;
- otro sube pistas nuevas, una detrás de otra;
- otro busca, una vez detrás de otra.

Con los fallos ya provocados empieza además una **segunda reproducción**, porque arrancar con dos almacenes caídos no es lo mismo que seguir sonando.

## Qué se comprueba

1. **Servicio.** Las dos reproducciones terminan enteras y sin cortes. Todas las subidas se confirman. Todas las búsquedas responden, con `complete = true`, y encuentran las pistas ya confirmadas.
2. **Recuperación.** Todos los objetos confirmados antes del fallo vuelven a tener 3 copias en almacenes accesibles, sin que nadie intervenga y con los fallos permanentes todavía presentes.
3. **Vuelta.** Al deshacer los fallos, los cinco almacenes responden y ningún objeto confirmado, tampoco los subidos durante el fallo, tiene menos de 3 copias.

## Predicción

| Afirmación | Predicción |
|---|---|
| Cortes | 0 en los 15 pares: hay 16 s de audio por delante y leer de otra réplica cuesta como mucho unos 2 s |
| Subidas y búsquedas | Ninguna falla: quedan 3 almacenes, que es lo que exige una subida. Pero son lentas, de unos 2 s, cuando un almacén no contesta (`kill`, `freeze`, `isolate`) |
| Recuperación con `kill`, `freeze` o `isolate` | Domina el tiempo de dar un almacén por perdido: con los plazos de la prueba, entre 5 y 15 s |
| Recuperación solo con `crash` | Menos de 2 s: vuelve con su disco y no hay nada que copiar |
| Recuperación solo con `lose-disk` | Menos de 5 s: el almacén vuelve vacío y los demás lo notan sin esperar a darlo por perdido |
| Par más delicado | `lose-disk` + `lose-disk`: hasta que se repara, del segmento elegido existe una sola copia en todo el sistema |

## Configuración

Plazos cortos, para no esperar minutos en cada par: `DTN_STORE_LOST_SECONDS=5`, `DTN_REPAIR_INTERVAL_SECONDS=3`, `DTN_PROBE_INTERVAL_SECONDS=1`, `DTN_GC_GRACE_SECONDS=20`. El resto, por defecto. Con los valores reales (60, 30 y 5 s) la recuperación tarda más, porque un almacén se da por perdido a los 60 s y no a los 5.

Para repetirlo, desde `native/`:

```bash
make pairs
```

## Resultado

Ejecutado el 27 de diciembre de 2026 en Linux x86-64 con 2 núcleos, Docker 29.10.2 y ffmpeg 6.1.1, sobre el commit `45203f3` (`feat/native-tls`). Una ejecución por par. Los datos están en [`E3-resultados/pairs.jsonl`](E3-resultados/pairs.jsonl).

| Par | Cortes (1.ª, 2.ª reproducción) | Subidas (la más lenta) | Búsquedas (la más lenta) | Fallos de los clientes | 3 copias de todo, tras el fallo | Todo en su sitio, tras deshacerlo |
|---|---|---|---|---|---|---|
| Control, sin fallos | 0, 0 | 79 (0,3 s) | 190 (0,1 s) | 0 | — | — |
| `crash` + `crash` | 0, 0 | 80 (0,3 s) | 191 (0,1 s) | 0 | 0,3 s | 0,1 s |
| `crash` + `kill` | 0, 0 | 31 (2,1 s) | 42 (2,0 s) | 0 | 10,4 s | 1,0 s |
| `crash` + `freeze` | 0, 0 | 28 (2,1 s) | 37 (2,0 s) | 0 | 12,6 s | 0,2 s |
| `crash` + `lose-disk` | 0, 0 | 78 (0,4 s) | 188 (1,0 s) | 0 | 2,0 s | 0,1 s |
| `crash` + `isolate` | 0, 0 | 28 (2,5 s) | 40 (2,0 s) | 0 | 10,2 s | 0,5 s |
| `kill` + `kill` | 0, 0 | 29 (2,1 s) | 38 (2,0 s) | 0 | 9,2 s | 0,8 s |
| `kill` + `freeze` | 0, 0 | 28 (2,0 s) | 36 (2,2 s) | 0 | 11,9 s | 0,8 s |
| `kill` + `lose-disk` | 0, 0 | 30 (2,0 s) | 40 (2,0 s) | 0 | 9,1 s | 1,1 s |
| `kill` + `isolate` | 0, 0 | 28 (2,5 s) | 37 (2,0 s) | 0 | 9,7 s | 1,3 s |
| `freeze` + `freeze` | 0, 0 | 28 (2,1 s) | 36 (2,2 s) | 0 | 12,6 s | 1,0 s |
| `freeze` + `lose-disk` | 0, 0 | 29 (2,0 s) | 37 (2,0 s) | 0 | 11,5 s | 0,8 s |
| `freeze` + `isolate` | 0, 0 | 28 (2,4 s) | 37 (2,0 s) | 0 | 11,4 s | 1,5 s |
| `lose-disk` + `lose-disk` | 0, 0 | 78 (1,1 s) | 189 (1,0 s) | 0 | 1,8 s | 0,2 s |
| `lose-disk` + `isolate` | 0, 0 | 28 (2,1 s) | 37 (2,0 s) | 0 | 10,1 s | 0,0 s |
| `isolate` + `isolate` | 0, 0 | 28 (2,5 s) | 38 (2,2 s) | 0 | 9,7 s | 0,0 s |

**Los 15 pares cumplen las tres comprobaciones.** Ninguna reproducción se cortó y ninguna subida ni búsqueda falló.

| Predicción | Resultado |
|---|---|
| 0 cortes | Se cumple en las 30 reproducciones |
| Ninguna subida ni búsqueda falla, pero son lentas si un almacén no contesta | Se cumple: hasta 2,5 s una subida y 2,2 s una búsqueda |
| Entre 5 y 15 s con `kill`, `freeze` o `isolate` | Se cumple: entre 9,1 y 12,6 s |
| Menos de 2 s solo con `crash` | Se cumple: 0,3 s |
| Menos de 5 s solo con `lose-disk` | Se cumple: 1,8 s |

**Control negativo.** Para saber que la prueba detecta un fallo real, se repitió `kill` + `kill` apagando además el tercer almacén del segmento, lo que supera F = 2. La prueba falla, como debe: las subidas terminan con `Unavailable`, las búsquedas responden `complete = false` y no se recuperan las 3 copias.

## Conclusión

Con dos componentes caídos a la vez, en cualquiera de las 15 combinaciones, el cliente conserva el servicio y el sistema recupera solo sus 3 copias. El coste es la **lentitud**: mientras un almacén no contesta, cada orden `dtn` espera unos 2 s, y en el mismo tiempo se completan 28–31 subidas en vez de 79. La segunda reproducción tarda unos 1,9 s en empezar, frente a 0,1 s sin fallos.

## Incertidumbre restante

- **Una ejecución por par.** Muestra que cada combinación se supera, no con qué frecuencia podría fallar.
- **Plazos cortos.** Falta medir la recuperación con los valores por defecto, que será más lenta.
- **Pocos datos.** Unos 50 objetos: con un catálogo grande domina el tiempo de copiar.
- **Los fallos no son simultáneos al milisegundo:** se provocan uno detrás de otro, en 0,2–1,7 s.
- **Un solo orden y un solo momento.** No se prueba el segundo fallo en mitad de la reparación del primero.
- **Red lenta o con pérdidas** no forma parte de los pares.
